package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// sessionCookie holds "<expiry unix seconds>.<hex HMAC>". The HMAC is keyed
// by CRATE_TOKEN, so the cookie never carries the token, cannot be forged
// without it, and stops working when the token changes.
const sessionCookie = "crate_session"

// sessionTTL is how long a login lasts.
const sessionTTL = 180 * 24 * time.Hour

// sessionMAC signs an expiry time with the token.
func (s *Server) sessionMAC(expiry int64) []byte {
	mac := hmac.New(sha256.New, []byte(s.token))
	mac.Write([]byte("crate-web-session|" + strconv.FormatInt(expiry, 10)))
	return mac.Sum(nil)
}

// newSession returns a cookie value valid for sessionTTL from now.
func (s *Server) newSession() (string, time.Time) {
	expires := s.now().Add(sessionTTL)
	exp := expires.Unix()
	return strconv.FormatInt(exp, 10) + "." + hex.EncodeToString(s.sessionMAC(exp)), expires
}

// validSession reports whether a cookie value is a live session.
func (s *Server) validSession(value string) bool {
	rawExp, rawMAC, ok := strings.Cut(value, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(rawExp, 10, 64)
	if err != nil || s.now().Unix() >= exp {
		return false
	}
	got, err := hex.DecodeString(rawMAC)
	if err != nil {
		return false
	}
	return hmac.Equal(got, s.sessionMAC(exp))
}

// authed reports whether the request may use the UI. Without a token the
// UI is open.
func (s *Server) authed(r *http.Request) bool {
	if s.token == "" {
		return true
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	return s.validSession(c.Value)
}

// tokenMatches compares a login attempt with the token in constant time.
func (s *Server) tokenMatches(got string) bool {
	gotSum := sha256.Sum256([]byte(got))
	wantSum := sha256.Sum256([]byte(s.token))
	return subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1
}

// requireSession sends a visitor without a valid session to /login. An
// htmx request gets an HX-Redirect, so the whole page moves rather than a
// login form landing inside a fragment.
func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.authed(r) {
			next(w, r)
			return
		}
		target := "/login"
		if r.Method == http.MethodGet && r.Header.Get("HX-Request") == "" {
			target += "?next=" + url.QueryEscape(r.URL.RequestURI())
		}
		if r.Header.Get("HX-Request") != "" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

// safeNext keeps a post-login redirect on this site.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.token == "" || s.authed(r) {
		http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "login", loginData{Next: safeNext(r.URL.Query().Get("next"))})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"))
	if s.token == "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if !s.tokenMatches(r.PostForm.Get("token")) {
		fmt.Printf("[web] Failed login from %s\n", r.RemoteAddr)
		s.render(w, http.StatusUnauthorized, "login", loginData{Next: next, Error: "That token is not right."})
		return
	}
	value, expires := s.newSession()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

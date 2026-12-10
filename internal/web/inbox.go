package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"tlmsc/internal/crate"
	"tlmsc/internal/store"
)

// inboxData is the inbox fragment.
type inboxData struct {
	Items []store.InboxItem
	// New is how many items wait for a decision, for the nav badges.
	New   int
	Error string
	// OOB adds the nav badges as out-of-band swaps, for fragment responses.
	OOB bool
}

// inboxCardData is one inbox card, with an error if an action on it
// failed.
type inboxCardData struct {
	store.InboxItem
	Error string
}

func (s *Server) inbox() inboxData {
	items, err := s.crate.Inbox(store.InboxNew)
	if err != nil {
		fmt.Printf("[web] %v\n", err)
		return inboxData{Error: "Couldn't read the inbox."}
	}
	return inboxData{Items: items, New: len(items)}
}

// inboxCount is the number of new items, for the badges after an action.
func (s *Server) inboxCount() int {
	n, err := s.crate.InboxNewCount()
	if err != nil {
		fmt.Printf("[web] %v\n", err)
	}
	return n
}

// handleInbox answers htmx with the inbox fragment and anyone else with
// the whole page, opened on the inbox.
func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("HX-Request") == "" || r.Header.Get("HX-History-Restore-Request") != "" {
		data := pageData{Queue: s.queue(), LoggedIn: s.token != "", Skeletons: make([]int, 6), Tab: "inbox", Inbox: s.inbox(), PushKey: s.pushKey(), Ask: s.ask != nil}
		s.render(w, http.StatusOK, "page", data)
		return
	}
	data := s.inbox()
	data.OOB = true
	s.render(w, http.StatusOK, "inbox", data)
}

// inboxID parses the {id} path value.
func inboxID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad inbox id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// handleInboxAccept requests an item's album and answers with its card,
// now showing it queued, and the badges. HX-Trigger refreshes the queue.
func (s *Server) handleInboxAccept(w http.ResponseWriter, r *http.Request) {
	id, ok := inboxID(w, r)
	if !ok {
		return
	}
	res, err := s.crate.InboxAccept(id)
	s.renderInboxResult(w, res, err, "Couldn't queue it. Try again.")
}

// handleInboxDismiss hides an item and answers with nothing in its place,
// plus the badges.
func (s *Server) handleInboxDismiss(w http.ResponseWriter, r *http.Request) {
	id, ok := inboxID(w, r)
	if !ok {
		return
	}
	res, err := s.crate.InboxDismiss(id)
	s.renderInboxResult(w, res, err, "Couldn't dismiss it. Try again.")
}

func (s *Server) renderInboxResult(w http.ResponseWriter, res *crate.InboxResult, err error, failed string) {
	if err != nil {
		fmt.Printf("[web] Inbox action failed: %v\n", err)
		http.Error(w, failed, http.StatusInternalServerError)
		return
	}
	if res == nil {
		// Gone: drop the card.
		s.render(w, http.StatusOK, "inbox-result", inboxResultData{New: s.inboxCount()})
		return
	}
	data := inboxResultData{Card: &inboxCardData{InboxItem: *res.Item}, New: s.inboxCount()}
	if res.Refused != "" {
		data.Card.Error = capitalize(res.Refused) + "."
	}
	if res.Job != nil {
		w.Header().Set("HX-Trigger", "queue-changed")
	}
	if res.Item.State == store.InboxDismissed {
		data.Card = nil
	}
	s.render(w, http.StatusOK, "inbox-result", data)
}

// inboxResultData is the answer to an inbox action: the card, or nothing
// when it should go, and the new count.
type inboxResultData struct {
	Card *inboxCardData
	New  int
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// originName labels where an inbox item came from.
func originName(origin string) string {
	switch {
	case origin == "fresh":
		return "New release"
	case origin == "weekly":
		return "Weekly pick"
	case strings.HasPrefix(origin, "friend:"):
		return "via " + strings.TrimPrefix(origin, "friend:")
	}
	return origin
}

// badgeData is the pair of nav badges counting new inbox items.
type badgeData struct {
	N   int
	OOB bool
}

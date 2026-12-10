package crate

import (
	"context"
	"strings"
	"time"

	"tlmsc/internal/listenbrainz"
)

// freshDays is how far back fresh releases go.
const freshDays = 14

// friendWindow and friendMinListens pick a followed user's albums: those
// played at least friendMinListens times in the last friendWindow.
const (
	friendWindow     = 7 * 24 * time.Hour
	friendMinListens = 3
)

// freshTypes are the release-group types worth an album slot; singles and
// the rest are left out.
var freshTypes = map[string]bool{"Album": true, "EP": true}

// ListenBrainzFeeds builds the inbox feeds for user: fresh releases (auto),
// their latest Weekly Exploration, and each followed user's most played
// albums of the week.
func ListenBrainzFeeds(lb *listenbrainz.Client, user string, follow []string) []Feed {
	feeds := []Feed{
		{Origin: "fresh", Auto: true, Fetch: func(ctx context.Context) ([]Discovery, error) {
			return freshDiscoveries(ctx, lb, user, time.Now())
		}},
		{Origin: "weekly", Fetch: func(ctx context.Context) ([]Discovery, error) {
			return weeklyDiscoveries(ctx, lb, user)
		}},
	}
	for _, friend := range follow {
		friend := strings.TrimSpace(friend)
		if friend == "" || strings.EqualFold(friend, user) {
			continue
		}
		feeds = append(feeds, Feed{Origin: "friend:" + friend, Fetch: func(ctx context.Context) ([]Discovery, error) {
			return friendDiscoveries(ctx, lb, friend, time.Now())
		}})
	}
	return feeds
}

// freshDiscoveries are the user's fresh albums and EPs released in the last
// freshDays days, up to today.
func freshDiscoveries(ctx context.Context, lb *listenbrainz.Client, user string, now time.Time) ([]Discovery, error) {
	releases, err := lb.FreshReleases(ctx, user, freshDays)
	if err != nil {
		return nil, err
	}
	today := now.UTC().Format("2006-01-02")
	oldest := now.UTC().AddDate(0, 0, -freshDays).Format("2006-01-02")
	var out []Discovery
	for _, r := range releases {
		if !freshTypes[r.ReleaseGroupPrimaryType] || r.ReleaseDate > today || r.ReleaseDate < oldest {
			continue
		}
		mbid := r.ReleaseMBID
		if mbid == "" {
			mbid = r.ReleaseGroupMBID
		}
		out = append(out, Discovery{
			Artist:      r.ArtistCreditName,
			Title:       r.ReleaseName,
			ReleaseDate: r.ReleaseDate,
			CoverURL:    listenbrainz.CoverURL(r.CAAReleaseMBID, r.CAAID),
			MBID:        mbid,
		})
	}
	return out, nil
}

// weeklyDiscoveries are the albums of the user's latest Weekly Exploration.
func weeklyDiscoveries(ctx context.Context, lb *listenbrainz.Client, user string) ([]Discovery, error) {
	pl, err := lb.WeeklyExploration(ctx, user)
	if err != nil || pl == nil {
		return nil, err
	}
	return albumDiscoveries(listenbrainz.AlbumsFromTracks(pl.Tracks)), nil
}

// friendDiscoveries are the albums friend played at least friendMinListens
// times in the last week.
func friendDiscoveries(ctx context.Context, lb *listenbrainz.Client, friend string, now time.Time) ([]Discovery, error) {
	listens, err := lb.Listens(ctx, friend, now.Add(-friendWindow))
	if err != nil {
		return nil, err
	}
	return albumDiscoveries(listenbrainz.AlbumsFromListens(listens, friendMinListens)), nil
}

func albumDiscoveries(albums []listenbrainz.Album) []Discovery {
	out := make([]Discovery, 0, len(albums))
	for _, a := range albums {
		out = append(out, Discovery{Artist: a.Artist, Title: a.Title, CoverURL: a.CoverURL, MBID: a.MBID})
	}
	return out
}

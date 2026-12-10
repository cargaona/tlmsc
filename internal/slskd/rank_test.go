package slskd

import (
	"fmt"
	"testing"
)

func bitrate(n int) *int { return &n }

// folder makes n audio files named like Soulseek paths under dir.
func folder(dir, ext string, n int, kbps *int) []File {
	var files []File
	for i := 1; i <= n; i++ {
		files = append(files, File{Filename: fmt.Sprintf(`%s\%02d - Track.%s`, dir, i, ext), Size: 1000, BitRate: kbps})
	}
	return files
}

func TestRankKeepsOnlyFoldersWithTheTrackCount(t *testing.T) {
	files := folder(`@@a\Music\Album`, "flac", 10, nil)
	files = append(files, File{Filename: `@@a\Music\Album\cover.jpg`}, File{Filename: `@@a\Music\Album\album.cue`})
	files = append(files, folder(`@@a\Music\Album (Deluxe)`, "flac", 12, nil)...)
	files = append(files, folder(`@@a\Music\Album\CD1`, "flac", 9, nil)...)

	got := Rank([]Response{{Username: "a", Files: files}}, 10)
	if len(got) != 1 || got[0].Directory != `@@a\Music\Album` || len(got[0].Files) != 10 {
		t.Fatalf("got %+v", got)
	}
	if Rank([]Response{{Username: "a", Files: files}}, 11) != nil {
		t.Error("a folder with 10 tracks matched an 11-track album")
	}
	if Rank([]Response{{Username: "a", Files: files}}, 0) != nil {
		t.Error("an unknown track count matched")
	}
}

func TestRankQualityOrder(t *testing.T) {
	responses := []Response{
		{Username: "mp3-256", Files: folder(`x\A`, "mp3", 3, bitrate(256)), HasFreeUploadSlot: true, UploadSpeed: 9e6},
		{Username: "mp3-320", Files: folder(`x\A`, "mp3", 3, bitrate(320)), UploadSpeed: 1},
		{Username: "flac", Files: folder(`x\A`, "flac", 3, nil), QueueLength: 50},
		{Username: "mp3-128", Files: folder(`x\A`, "mp3", 3, bitrate(128)), HasFreeUploadSlot: true, UploadSpeed: 9e7},
		{Username: "mp3-vbr", Files: folder(`x\A`, "mp3", 3, nil)},
		{Username: "ogg", Files: folder(`x\A`, "ogg", 3, nil)},
	}
	got := Rank(responses, 3)
	var users []string
	for _, c := range got {
		users = append(users, c.Username)
	}
	want := []string{"flac", "mp3-320", "mp3-256", "mp3-vbr", "ogg"}
	if fmt.Sprint(users) != fmt.Sprint(want) {
		t.Errorf("order = %v, want %v (128 kbps dropped)", users, want)
	}
}

// A folder is as good as its worst file: one 128 kbps track drops it, one
// MP3 among FLACs makes it an MP3 folder.
func TestRankWorstFileDecides(t *testing.T) {
	mixed := append(folder(`m\A`, "flac", 2, nil), File{Filename: `m\A\03.mp3`, BitRate: bitrate(320)})
	bad := append(folder(`b\A`, "mp3", 2, bitrate(320)), File{Filename: `b\A\03.mp3`, BitRate: bitrate(128)})
	got := Rank([]Response{
		{Username: "bad", Files: bad},
		{Username: "mixed", Files: mixed},
		{Username: "flac", Files: folder(`f\A`, "flac", 3, nil)},
	}, 3)
	if len(got) != 2 || got[0].Username != "flac" || got[1].Username != "mixed" || got[1].Tier != tierMP3320 {
		t.Errorf("got %+v", got)
	}
}

func TestRankTieBreaks(t *testing.T) {
	f := folder(`x\A`, "flac", 2, nil)
	got := Rank([]Response{
		{Username: "slow-queue", Files: f, UploadSpeed: 100, QueueLength: 9},
		{Username: "busy-fast", Files: f, UploadSpeed: 1000},
		{Username: "free-slow", Files: f, HasFreeUploadSlot: true, UploadSpeed: 10},
		{Username: "short-queue", Files: f, UploadSpeed: 100, QueueLength: 1},
		{Username: "free-fast", Files: f, HasFreeUploadSlot: true, UploadSpeed: 500},
	}, 2)
	var users []string
	for _, c := range got {
		users = append(users, c.Username)
	}
	want := []string{"free-fast", "free-slow", "busy-fast", "short-queue", "slow-queue"}
	if fmt.Sprint(users) != fmt.Sprint(want) {
		t.Errorf("order = %v, want %v", users, want)
	}
}

func TestExtensionFallsBackToFilename(t *testing.T) {
	if got := extension(File{Filename: `a\b\01 Song.FLAC`}); got != "flac" {
		t.Errorf("extension = %q", got)
	}
	if got := extension(File{Filename: `a\b\01.mp3`, Extension: "MP3"}); got != "mp3" {
		t.Errorf("extension = %q", got)
	}
}

func TestSearchTextAndFolderName(t *testing.T) {
	if got := SearchText("AC/DC", "Back in Black (Remastered)"); got != "AC DC Back in Black Remastered" {
		t.Errorf("SearchText = %q", got)
	}
	if got := SearchText("Jay-Z", "-"); got != "Jay Z" {
		t.Errorf("SearchText = %q", got)
	}
	if got := FolderName(Album{Artist: "AC/DC", Title: "Back in Black", Year: 1980}); got != "AC_DC - Back in Black (1980) [slskd]" {
		t.Errorf("FolderName = %q", got)
	}
	if got := FolderName(Album{Artist: "A", Title: "T"}); got != "A - T [slskd]" {
		t.Errorf("FolderName = %q", got)
	}
}

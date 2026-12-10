package slskd

import (
	"path"
	"sort"
	"strings"
)

// Quality tiers of a candidate folder, best first. A folder is as good as
// its worst audio file.
const (
	tierDropped = iota
	tierOther
	tierMP3320
	tierFLAC
)

// minMP3Bitrate is the lowest MP3 bitrate (kbps) worth downloading.
const minMP3Bitrate = 192

// audioExts are the file extensions counted as tracks.
var audioExts = map[string]bool{
	"flac": true, "mp3": true, "m4a": true, "aac": true, "ogg": true,
	"opus": true, "wav": true, "aiff": true, "aif": true, "wv": true, "ape": true, "alac": true,
}

// Candidate is one user's folder holding the whole album.
type Candidate struct {
	Username  string
	Directory string
	// Files are the folder's audio files, one per track.
	Files             []File
	Tier              int
	HasFreeUploadSlot bool
	UploadSpeed       int
	QueueLength       int64
}

// Rank turns search responses into the folders worth downloading, best
// first. A folder qualifies when its audio file count equals tracks and none
// of its files is an MP3 under 192 kbps. FLAC beats MP3 at 320 kbps or more,
// which beats everything else; ties go to a free upload slot, then the
// faster upload speed, then the shorter queue.
func Rank(responses []Response, tracks int) []Candidate {
	if tracks <= 0 {
		return nil
	}
	var out []Candidate
	for _, r := range responses {
		byDir := map[string][]File{}
		var dirs []string
		for _, f := range r.Files {
			if !audioExts[extension(f)] {
				continue
			}
			dir := remoteDir(f.Filename)
			if _, ok := byDir[dir]; !ok {
				dirs = append(dirs, dir)
			}
			byDir[dir] = append(byDir[dir], f)
		}
		for _, dir := range dirs {
			files := byDir[dir]
			if len(files) != tracks {
				continue
			}
			tier := folderTier(files)
			if tier == tierDropped {
				continue
			}
			out = append(out, Candidate{
				Username:          r.Username,
				Directory:         dir,
				Files:             files,
				Tier:              tier,
				HasFreeUploadSlot: r.HasFreeUploadSlot,
				UploadSpeed:       r.UploadSpeed,
				QueueLength:       r.QueueLength,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Tier != b.Tier {
			return a.Tier > b.Tier
		}
		if a.HasFreeUploadSlot != b.HasFreeUploadSlot {
			return a.HasFreeUploadSlot
		}
		if a.UploadSpeed != b.UploadSpeed {
			return a.UploadSpeed > b.UploadSpeed
		}
		return a.QueueLength < b.QueueLength
	})
	return out
}

// folderTier is the tier of a folder's worst file.
func folderTier(files []File) int {
	tier := tierFLAC
	for _, f := range files {
		tier = min(tier, fileTier(f))
	}
	return tier
}

func fileTier(f File) int {
	switch extension(f) {
	case "flac":
		return tierFLAC
	case "mp3":
		if f.BitRate == nil {
			return tierOther
		}
		switch {
		case *f.BitRate < minMP3Bitrate:
			return tierDropped
		case *f.BitRate >= 320:
			return tierMP3320
		}
	}
	return tierOther
}

// extension is a file's lower-case extension without the dot, from the
// filename when slskd leaves Extension empty (it often does).
func extension(f File) string {
	ext := strings.TrimPrefix(strings.ToLower(f.Extension), ".")
	if ext == "" {
		ext = strings.TrimPrefix(strings.ToLower(path.Ext(remoteBase(f.Filename))), ".")
	}
	return ext
}

// remoteDir is the directory part of a Soulseek path, which uses
// backslashes ("@@abcd\Music\Artist\Album\01.flac" -> "@@abcd\Music\Artist\Album").
func remoteDir(filename string) string {
	i := strings.LastIndexAny(filename, `\/`)
	if i < 0 {
		return ""
	}
	return filename[:i]
}

// remoteBase is the last segment of a Soulseek path.
func remoteBase(filename string) string {
	return filename[strings.LastIndexAny(filename, `\/`)+1:]
}

package streamrip

type Album struct {
	ID         string
	Title      string
	Artist     string
	Year       int
	Source     string
	URL        string
	CoverURL   string
	Quality    string
	TrackCount int
}

type Progress struct {
	Percent         int
	Status          string
	CurrentTrack    string
	BytesDownloaded int64
	TotalBytes      int64
	// Reason is a plain, user-facing explanation of a failure (e.g. a dead
	// provider login). Empty when there is nothing useful to tell the user.
	Reason string
}

type DownloadJob struct {
	ID       string
	Album    Album
	DestPath string
	Source   string
	Retries  int
}

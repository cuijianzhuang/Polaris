package store

import "time"

// ClientAsset is one downloadable file of a synced client release:
// a platform package from the polaris-client GitHub release, kept
// under <data>/downloads/client/<version>/ after its sha256 was
// verified against the release's sha256sums.txt.
type ClientAsset struct {
	Name   string `json:"name"` // asset file name, e.g. polaris-client-v0.1.0-windows-amd64.zip
	OS     string `json:"os"`   // windows / darwin / linux
	Arch   string `json:"arch"` // amd64 / arm64
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ClientRelease is one polaris-client release the panel has synced
// from GitHub (client distribution, design polaris-client-plan C3 /
// M3 server side). A sync downloads the newest release's assets,
// verifies every one against the release's sha256sums.txt and only
// then replaces the row for that version; the version the portal
// page and the client-update feed serve is the one named by the
// client_dist_current setting, so a failed sync never disturbs the
// release already being served.
type ClientRelease struct {
	ID          string              `gorm:"primaryKey;size:32" json:"id"`
	Version     string              `gorm:"size:64;not null;uniqueIndex" json:"version"` // release tag, e.g. v0.1.0
	Notes       string              `gorm:"type:text" json:"notes"`                      // release body (markdown, as published)
	PublishedAt time.Time           `json:"publishedAt"`
	SyncedAt    time.Time           `json:"syncedAt"`
	Assets      JSON[[]ClientAsset] `json:"assets"`
	CreatedAt   time.Time           `json:"createdAt"`
	UpdatedAt   time.Time           `json:"updatedAt"`
}

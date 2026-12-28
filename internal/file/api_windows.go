// Package file indexes local Windows volumes for trusted application callers.
// Only Query and Result cross the model boundary. Session comes from Core.
package file

import (
	"errors"
	"io"
	"time"
)

var (
	ErrDenied       = errors.New("denied")
	ErrBusy         = errors.New("busy")
	ErrStale        = errors.New("stale_ref")
	ErrCursor       = errors.New("cursor_expired")
	ErrInvalid      = errors.New("invalid_request")
	ErrClosed       = errors.New("closed")
	ErrNoSupplement = errors.New("当前磁盘没有可补充扫描的子目录")
)

type Config struct {
	// Index maps application root IDs to absolute, non-overlapping directories.
	Index              map[string]string
	Search, Send, Deny []string
	CacheDir           string
	RefTTL             time.Duration
	// Optional local service instance for each drive, e.g. "D:" -> "papers".
	Services map[string]string
}
type Scope struct {
	Session string
	RootIDs []string
}
type Query struct {
	Keywords       []string   `json:"keywords"`
	ParentKeywords []string   `json:"parent_keywords"`
	MatchMode      string     `json:"match_mode"`
	RootIDs        []string   `json:"root_ids"`
	Extensions     []string   `json:"extensions"`
	ModifiedFrom   *time.Time `json:"modified_from"`
	ModifiedBefore *time.Time `json:"modified_before"`
	MinSize        *int64     `json:"min_size"`
	MaxSize        *int64     `json:"max_size"`
	Sort           string     `json:"sort"`
	Limit          int        `json:"limit"`
	Cursor         string     `json:"cursor"`
}
type Ref string
type Item struct {
	Ref        Ref       `json:"ref"`
	Name       string    `json:"name"`
	Parent     string    `json:"parent"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
	Entity     string    `json:"-"`
}
type Result struct {
	Items []Item `json:"items"`
	Total int    `json:"total"`
	// Complete indicates that a search finished over the usable roots. Skipped
	// signals that some requested locations or candidates were unavailable.
	Complete   bool     `json:"complete"`
	Skipped    bool     `json:"skipped,omitempty"`
	Reasons    []string `json:"reasons"`
	NextCursor *string  `json:"next_cursor"`
}

// DirectoryIssue is for local diagnostics only. Never send these paths to
// the model, include them in Result or use them as file access credentials.
type DirectoryIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}
type Attachment struct {
	// Rewind the validated read-only handle for digest and streaming upload.
	io.ReadSeekCloser
	Name string
	Size int64
}
type Status struct {
	Drive, GUID, Filesystem, Mode, State                string
	Serial                                              uint32
	Files, Paths, Directories, Skipped, Errors, Pending int
	Generation, JournalID, NextUSN                      uint64
	LastSync                                            time.Time
	Restored                                            bool
	IssueCount                                          int
	Issues                                              []DirectoryIssue
	CanSupplement                                       bool
	Supplemented                                        int
}

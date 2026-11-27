package main

// Stage 1 (FR-40..FR-45) implements the metadata journal here. The record
// schema is fixed by FR-41 and duplicated below so that the corpus tests and
// the reviewer can check it before any file is ever moved.
type indexRecord struct {
	V     int    `json:"v"`     // schema version, always 1
	ID    string `json:"id"`    // name inside the trash directory
	Src   string `json:"src"`   // original absolute path (dir part resolved)
	State string `json:"state"` // staged|trashed|restored|purged|missing|error
	UTC   string `json:"utc"`   // RFC 3339, always UTC (FR-31, FR-41)
	UID   int    `json:"uid"`
	GID   int    `json:"gid"`
	Mode  string `json:"mode"` // octal string, e.g. "0644"
	Type  string `json:"type"` // file|dir|symlink|fifo|socket|chardev|blockdev
	Size  int64  `json:"size"`
	Dev   uint64 `json:"dev"`
	Ino   uint64 `json:"ino"`
	Nlink uint64 `json:"nlink"`
	Err   string `json:"err,omitempty"`
}

// TODO(stage 1): append-only JSONL writer with flock (FR-43), two-phase
// staged->trashed journaling (FR-42), tolerant reader (FR-44) and the
// --fsck --compact rewrite (FR-45).

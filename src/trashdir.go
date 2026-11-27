package main

// trashDirName is the per-filesystem trash directory name (FR-25).
//
// TODO(stage 1): §6 promises the TRASH_DIRNAME override; read the environment
// once in main and pass the value down instead of using this constant.
const trashDirName = ".trash"

// indexName is the per-user metadata journal inside <trash>/<uid>/ (FR-40).
const indexName = "index.jsonl"

// Directory modes (FR-25). They are applied explicitly with mkdir+chmod so the
// process umask cannot weaken them.
const (
	trashRootMode = 0o1777 // <fs-root>/.trash: shared, sticky
	perUserMode   = 0o0700 // <fs-root>/.trash/<uid>
	indexFileMode = 0o0600 // <fs-root>/.trash/<uid>/index.jsonl
)

// TODO(stage 1, FR-20..FR-28): discovery of <fs-root>, creation of the trash
// directory and the per-user subdirectory, the ownership/mode checks of FR-26
// and the dirfd-relative helpers of FR-27.

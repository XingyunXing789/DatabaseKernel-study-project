// Package common holds shared constants and types used across layers.
package common

// PageSize is the fixed size of one database page in bytes.
const PageSize = 4096

// PageID identifies a page inside a database file.
// Pages 0..N-1 map to file offsets 0..(N-1)*PageSize.
type PageID int32

// InvalidPageID is a sentinel meaning "no page".
const InvalidPageID PageID = -1

// FrameID identifies a slot (frame) inside the buffer pool.
// A frame holds at most one page at a time.
type FrameID int32

package storage

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"time"
)

// ZIP limits: archive/zip is used without ZIP64, as groot's zip.ts.
const (
	MaxZipEntries = 0xffff
	MaxZipBytes   = 0xffffffff
)

// ZipLimitError reports a folder too big for a classic ZIP (a 413).
type ZipLimitError struct{ Message string }

func (e *ZipLimitError) Error() string { return e.Message }

// ZipEntry is one archive member. A name ending in "/" is a directory.
type ZipEntry struct {
	Name         string
	Size         int64
	LastModified *time.Time
	Key          string // the object to read; unused for a directory
}

// Sizes archive/zip writes for a stored entry whose header carries a
// Modified time (archive/zip/writer.go).
const (
	zipLocalHeader    = 30
	zipCentralHeader  = 46
	zipDataDescriptor = 16 // files only: archive/zip writes none for a directory
	zipExtTime        = 9  // extended-timestamp extra field, in both headers
	zipEnd            = 22
	zipEnd64          = 56 + 20 // ZIP64 end record and locator, written at 65535 records
)

// ZipSize is the exact length ZipWrite produces for entries, or a
// ZipLimitError past the classic format's limits.
func ZipSize(entries []ZipEntry) (int64, error) {
	if len(entries) > MaxZipEntries {
		return 0, &ZipLimitError{fmt.Sprintf("A ZIP holds at most %d entries", MaxZipEntries)}
	}
	total := int64(zipEnd)
	if len(entries) == MaxZipEntries {
		total += zipEnd64
	}
	for _, e := range entries {
		n := int64(len(e.Name))
		if n > 0xffff {
			return 0, &ZipLimitError{"Entry name too long: " + e.Name}
		}
		total += zipLocalHeader + zipCentralHeader + 2*(n+zipExtTime)
		if !isDirEntry(e) {
			total += e.Size + zipDataDescriptor
		}
	}
	if total >= MaxZipBytes {
		return 0, &ZipLimitError{"A ZIP without ZIP64 must be under 4 GiB"}
	}
	return total, nil
}

func isDirEntry(e ZipEntry) bool { return len(e.Name) > 0 && e.Name[len(e.Name)-1] == '/' }

var zipEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// ErrZipSizeChanged is returned when an object's length no longer matches
// the listing it was sized from: the archive would be corrupt.
var ErrZipSizeChanged = errors.New("storage: file changed while it was being zipped")

// ZipWrite streams a stored (not deflated) ZIP of entries to w, opening
// each file with open only when the archive reaches it.
func ZipWrite(w io.Writer, entries []ZipEntry, open func(ZipEntry) (io.ReadCloser, error)) error {
	zw := zip.NewWriter(w)
	for _, e := range entries {
		modified := zipEpoch
		if e.LastModified != nil && e.LastModified.After(zipEpoch) {
			modified = e.LastModified.UTC()
		}
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: e.Name, Method: zip.Store, Modified: modified})
		if err != nil {
			return err
		}
		if isDirEntry(e) || e.Size == 0 {
			continue
		}
		if err := copyEntry(fw, e, open); err != nil {
			return err
		}
	}
	return zw.Close()
}

func copyEntry(fw io.Writer, e ZipEntry, open func(ZipEntry) (io.ReadCloser, error)) error {
	rc, err := open(e)
	if err != nil {
		return err
	}
	defer rc.Close()
	n, err := io.CopyN(fw, rc, e.Size)
	if err == io.EOF || (err == nil && n < e.Size) {
		return fmt.Errorf("%w: %s shrank", ErrZipSizeChanged, e.Name)
	}
	if err != nil {
		return err
	}
	if m, _ := rc.Read(make([]byte, 1)); m > 0 {
		return fmt.Errorf("%w: %s grew", ErrZipSizeChanged, e.Name)
	}
	return nil
}

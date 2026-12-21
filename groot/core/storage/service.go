package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/ratelimit"
)

// MaxUploadFiles is the most files one upload request accepts.
const MaxUploadFiles = 50

// UploadPath is the upload route, relative to the router prefix (usually
// /api/v1): list prefix+UploadPath in the server's LargeBodyPaths so the
// app's 1 MiB body limit steps aside for the route's own limit.
const UploadPath = "/storage/files/upload"

// FolderMarker is the object CreateFolder writes; a folder download turns
// it into a directory entry.
const FolderMarker = ".keep"

// Options configures the storage service and routes.
type Options struct {
	// Adapter stores the objects (required): NewLocal(env.UploadsDir) in
	// the app, NewMemory in tests.
	Adapter Adapter
	// Config supplies Storage.MaxUploadBytes (required).
	Config *config.Config
	// RequireSession guards every route (required): auth's
	// Service.RequireSession.
	RequireSession api.Middleware
	// Limits applies the Storage and Upload rate limits; nil disables them.
	Limits *ratelimit.Set
}

// Service holds the operations the routes use (groot's storage.service).
// It trusts its input: folders end with "/" (or are "" for the root) and
// paths are validated by the routes.
type Service struct {
	adapter Adapter
	opts    Options
}

// New returns the service. It panics when a required option is missing.
func New(opts Options) *Service {
	if opts.Adapter == nil || opts.Config == nil || opts.RequireSession == nil {
		panic("storage.New: Adapter, Config and RequireSession are required")
	}
	return &Service{adapter: opts.Adapter, opts: opts}
}

// Adapter returns the storage adapter.
func (s *Service) Adapter() Adapter { return s.adapter }

// FileInfo is one entry of GET /storage/files.
type FileInfo struct {
	Key          string  `json:"key"`
	Name         string  `json:"name"`
	Size         int64   `json:"size"`
	LastModified *string `json:"lastModified"` // ISO 8601, null for folders
	IsDirectory  bool    `json:"isDirectory"`
}

// UploadFilesResult is the body of POST /storage/files/upload.
type UploadFilesResult struct {
	UploadedFiles []string       `json:"uploadedFiles"`
	FailedFiles   []FailedUpload `json:"failedFiles"`
}

// FailedUpload is one file an upload could not store.
type FailedUpload struct {
	FilePath string `json:"filePath"`
	Error    string `json:"error"`
}

// isoTime formats t as JavaScript's Date.toISOString does.
func isoTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format("2006-01-02T15:04:05.000Z")
	return &s
}

// each calls fn for every page of a listing.
func (s *Service) each(ctx context.Context, opts ListOptions, fn func(ListResult)) error {
	for {
		page, err := s.adapter.List(ctx, opts)
		if err != nil {
			return err
		}
		fn(page)
		if page.Cursor == "" {
			return nil
		}
		opts.Cursor = page.Cursor
	}
}

// ListFiles returns one folder level: sub-folders first, then files, each
// by name (case-insensitive, then byte order).
func (s *Service) ListFiles(ctx context.Context, folder string) ([]FileInfo, error) {
	var dirs, files []FileInfo
	err := s.each(ctx, ListOptions{Prefix: folder, Delimiter: "/"}, func(page ListResult) {
		for _, p := range page.Prefixes {
			dirs = append(dirs, FileInfo{Key: p, Name: p[len(folder) : len(p)-1], IsDirectory: true})
		}
		for _, o := range page.Objects {
			files = append(files, FileInfo{Key: o.Key, Name: o.Key[len(folder):], Size: o.Size, LastModified: isoTime(o.LastModified)})
		}
	})
	if err != nil {
		return nil, err
	}
	byName := func(list []FileInfo) {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
			if a != b {
				return a < b
			}
			return list[i].Name < list[j].Name
		})
	}
	byName(dirs)
	byName(files)
	return append(append(make([]FileInfo, 0, len(dirs)+len(files)), dirs...), files...), nil
}

// Upload is one file to store.
type Upload struct {
	FilePath    string
	Body        io.Reader
	ContentType string
}

// UploadFiles stores each file; one failure does not stop the others.
func (s *Service) UploadFiles(ctx context.Context, uploads []Upload) UploadFilesResult {
	res := UploadFilesResult{UploadedFiles: []string{}, FailedFiles: []FailedUpload{}}
	for _, u := range uploads {
		obj, err := s.adapter.Put(ctx, u.FilePath, u.Body, u.ContentType)
		if err != nil {
			res.FailedFiles = append(res.FailedFiles, FailedUpload{FilePath: u.FilePath, Error: err.Error()})
			continue
		}
		res.UploadedFiles = append(res.UploadedFiles, obj.Key)
	}
	return res
}

// OpenFile opens a file for download; a missing one is a 404.
func (s *Service) OpenFile(ctx context.Context, filePath string) (io.ReadCloser, Object, error) {
	rc, obj, err := s.adapter.Open(ctx, filePath)
	if errors.Is(err, ErrNotFound) {
		return nil, Object{}, api.NotFound("File not found: " + filePath)
	}
	return rc, obj, err
}

// DeleteFiles deletes the files; missing ones are ignored.
func (s *Service) DeleteFiles(ctx context.Context, filePaths []string) error {
	return s.adapter.Delete(ctx, filePaths)
}

// CreateFolder writes the folder's .keep marker; folderPath ends with "/".
func (s *Service) CreateFolder(ctx context.Context, folderPath string) (string, error) {
	_, err := s.adapter.Put(ctx, folderPath+FolderMarker, strings.NewReader(""), "text/plain")
	return folderPath, err
}

// DeleteFolder deletes every object under the prefix (ending with "/")
// and returns how many it removed.
func (s *Service) DeleteFolder(ctx context.Context, folderPath string) (int, error) {
	var keys []string
	if err := s.each(ctx, ListOptions{Prefix: folderPath}, func(page ListResult) {
		for _, o := range page.Objects {
			keys = append(keys, o.Key)
		}
	}); err != nil {
		return 0, err
	}
	if len(keys) == 0 {
		return 0, nil
	}
	return len(keys), s.adapter.Delete(ctx, keys)
}

func (s *Service) requireSource(ctx context.Context, oldPath string) error {
	_, err := s.adapter.Head(ctx, oldPath)
	if errors.Is(err, ErrNotFound) {
		return api.NotFound("Source file not found: " + oldPath)
	}
	return err
}

// CopyFile copies oldPath to newPath (overwriting it); 404 when oldPath is missing.
func (s *Service) CopyFile(ctx context.Context, oldPath, newPath string) error {
	if err := s.requireSource(ctx, oldPath); err != nil {
		return err
	}
	return s.adapter.Copy(ctx, oldPath, newPath)
}

// RenameFile moves oldPath to newPath (copy, then delete). Renaming onto
// itself keeps the file.
func (s *Service) RenameFile(ctx context.Context, oldPath, newPath string) error {
	if oldPath == newPath {
		return s.requireSource(ctx, oldPath)
	}
	if err := s.CopyFile(ctx, oldPath, newPath); err != nil {
		return err
	}
	return s.adapter.Delete(ctx, []string{oldPath})
}

// FolderZip is a folder download, ready to stream.
type FolderZip struct {
	FileName string
	Size     int64
	Entries  []ZipEntry
}

// FolderZip lists a folder ("" for everything) as ZIP entries named from
// the folder itself down; .keep markers become directory entries. 404 when
// it holds nothing, 413 past the ZIP limits.
func (s *Service) FolderZip(ctx context.Context, folderPath string) (FolderZip, error) {
	parent := ""
	if folderPath != "" {
		parent = folderPath[:strings.LastIndex(folderPath[:len(folderPath)-1], "/")+1]
	}
	var entries []ZipEntry
	if err := s.each(ctx, ListOptions{Prefix: folderPath}, func(page ListResult) {
		for _, o := range page.Objects {
			name := o.Key[len(parent):]
			e := ZipEntry{Name: name, Size: o.Size, LastModified: o.LastModified, Key: o.Key}
			if name == FolderMarker || strings.HasSuffix(name, "/"+FolderMarker) {
				e.Name, e.Size = strings.TrimSuffix(name, FolderMarker), 0
			}
			if e.Name != "" { // the root's own marker
				entries = append(entries, e)
			}
		}
	}); err != nil {
		return FolderZip{}, err
	}
	if len(entries) == 0 {
		shown := folderPath
		if shown == "" {
			shown = "/"
		}
		return FolderZip{}, api.NotFound("Folder not found: " + shown)
	}
	size, err := ZipSize(entries)
	if err != nil {
		var limit *ZipLimitError
		if errors.As(err, &limit) {
			return FolderZip{}, api.NewError(http.StatusRequestEntityTooLarge, api.CodePayloadTooLarge, limit.Message)
		}
		return FolderZip{}, err
	}
	name := "storage"
	if folderPath != "" {
		name = folderPath[len(parent) : len(folderPath)-1]
	}
	return FolderZip{FileName: name + ".zip", Size: size, Entries: entries}, nil
}

// WriteZip streams z to w, reading each object as the archive reaches it.
func (s *Service) WriteZip(ctx context.Context, w io.Writer, z FolderZip) error {
	return ZipWrite(w, z.Entries, func(e ZipEntry) (io.ReadCloser, error) {
		rc, _, err := s.adapter.Open(ctx, e.Key)
		if errors.Is(err, ErrNotFound) {
			return nil, errors.New(e.Key + " was deleted while it was being zipped")
		}
		return rc, err
	})
}

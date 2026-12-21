package storage

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
)

const (
	msgUndefinedString = "Invalid input: expected string, received undefined"
	msgUndefinedArray  = "Invalid input: expected array, received undefined"
	msgInvalidFilePath = "Invalid file path"
	msgInvalidFolder   = "Invalid folder path"
	msgFolderRequired  = "Folder path is required"
	msgFileRequired    = "File path is required"
)

// checkFilePath adds groot's filePathSchema messages for p under field.
func checkFilePath(f api.Fields, field string, p *string) {
	switch {
	case p == nil:
		f.Add(field, msgUndefinedString)
	case *p == "":
		f.Add(field, msgFileRequired)
		f.Add(field, msgInvalidFilePath)
	case !ValidKey(*p):
		f.Add(field, msgInvalidFilePath)
	}
}

// NormalizeFolder is groot's folderPathSchema: surrounding slashes are
// optional, "" is the root, anything else becomes "a/b/". ok is false for
// a path with an empty, "." or ".." segment or a "\".
func NormalizeFolder(raw string) (folder string, ok bool) {
	v := strings.Trim(raw, "/")
	if v == "" {
		return "", true
	}
	if !ValidKey(v) {
		return "", false
	}
	return v + "/", true
}

// folderField validates an optional folder (missing means the root).
func folderField(f api.Fields, field string, raw *string, required bool) string {
	if raw == nil {
		if required {
			f.Add(field, msgUndefinedString)
		}
		return ""
	}
	folder, ok := NormalizeFolder(*raw)
	if !ok {
		f.Add(field, msgInvalidFolder)
	} else if required && folder == "" {
		f.Add(field, msgFolderRequired)
	}
	return folder
}

func query(r *http.Request, name string) *string {
	q := r.URL.Query()
	if !q.Has(name) {
		return nil
	}
	v := q.Get(name)
	return &v
}

type deleteFilesInput struct {
	FilePaths *[]string `json:"filePaths"`
}

func (in *deleteFilesInput) Validate() error {
	f := api.Fields{}
	switch {
	case in.FilePaths == nil:
		f.Add("filePaths", msgUndefinedArray)
	case len(*in.FilePaths) == 0:
		f.Add("filePaths", "At least one file path is required")
	default:
		for i, p := range *in.FilePaths {
			checkFilePath(f, "filePaths."+strconv.Itoa(i), &p)
		}
	}
	return f.Err()
}

type renameInput struct {
	OldPath *string `json:"oldPath"`
	NewPath *string `json:"newPath"`
}

func (in *renameInput) Validate() error {
	f := api.Fields{}
	checkFilePath(f, "oldPath", in.OldPath)
	checkFilePath(f, "newPath", in.NewPath)
	return f.Err()
}

type createFolderInput struct {
	FolderPath *string `json:"folderPath"`
	folder     string
}

func (in *createFolderInput) Validate() error {
	f := api.Fields{}
	in.folder = folderField(f, "folderPath", in.FolderPath, true)
	return f.Err()
}

var activeContent = regexp.MustCompile(`(?i)html|svg|xml|javascript`)

// IsActiveContentType reports content a browser would run script for
// (HTML, SVG, XML, JavaScript); downloads serve it as an attachment.
func IsActiveContentType(contentType string) bool { return activeContent.MatchString(contentType) }

var textType = regexp.MustCompile(`(?i)^text/`)
var hasCharset = regexp.MustCompile(`(?i);\s*charset=`)

// withTextCharset labels text without a charset as UTF-8, so browsers do
// not decode it as windows-1252.
func withTextCharset(contentType string) string {
	if !textType.MatchString(contentType) || hasCharset.MatchString(contentType) {
		return contentType
	}
	return contentType + "; charset=utf-8"
}

// DispositionFileName is groot's sanitizeFileName: the filename parameter
// of a Content-Disposition header, RFC 5987-encoded when not ASCII.
func DispositionFileName(name string) string {
	name = strings.NewReplacer("\r", "", "\n", "", `"`, "").Replace(name)
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] > 0x7e {
			return `filename="download"; filename*=UTF-8''` + encodeURIComponent(name)
		}
	}
	return `filename="` + name + `"`
}

// encodeURIComponent escapes as JavaScript's encodeURIComponent.
func encodeURIComponent(s string) string {
	const unreserved = "-_.!~*'()"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(unreserved, c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// tooLarge is the upload limit's refusal (Hono's bodyLimit wording).
func tooLarge() error {
	return api.NewError(http.StatusRequestEntityTooLarge, api.CodePayloadTooLarge, "Payload Too Large")
}

// Register adds the /storage routes to rt (rt's prefix is usually /api/v1).
func (s *Service) Register(rt *api.Router) {
	mw := []api.Middleware{s.opts.RequireSession}
	var uploadLimit []api.Middleware
	if s.opts.Limits != nil {
		mw = append(mw, s.opts.Limits.Storage.Middleware())
		uploadLimit = []api.Middleware{s.opts.Limits.Upload.Middleware()}
	}
	g := rt.Group("/storage", mw...)

	g.Get("/files", func(w http.ResponseWriter, r *http.Request) error {
		f := api.Fields{}
		folder := folderField(f, "folder", query(r, "folder"), false)
		if err := f.Err(); err != nil {
			return err
		}
		files, err := s.ListFiles(r.Context(), folder)
		if err != nil {
			return err
		}
		return api.Send(w, files)
	})

	g.Post("/files/upload", s.upload, uploadLimit...)

	g.Get("/files/download", func(w http.ResponseWriter, r *http.Request) error {
		f := api.Fields{}
		p := query(r, "filePath")
		checkFilePath(f, "filePath", p)
		if err := f.Err(); err != nil {
			return err
		}
		rc, obj, err := s.OpenFile(r.Context(), *p)
		if err != nil {
			return err
		}
		defer rc.Close()
		disposition := "inline"
		if IsActiveContentType(obj.ContentType) {
			disposition = "attachment"
		}
		h := w.Header()
		h.Set("Content-Type", withTextCharset(obj.ContentType))
		h.Set("Content-Disposition", disposition+"; "+DispositionFileName(baseName(*p)))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Length", strconv.FormatInt(obj.Size, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, rc)
		return nil
	})

	g.Delete("/files", func(w http.ResponseWriter, r *http.Request) error {
		var in deleteFilesInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		if err := s.DeleteFiles(r.Context(), *in.FilePaths); err != nil {
			return err
		}
		return api.NoContent(w)
	})

	g.Put("/files/rename", func(w http.ResponseWriter, r *http.Request) error {
		var in renameInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		if err := s.RenameFile(r.Context(), *in.OldPath, *in.NewPath); err != nil {
			return err
		}
		return api.Send(w, map[string]string{"newPath": *in.NewPath})
	})

	g.Post("/folders", func(w http.ResponseWriter, r *http.Request) error {
		var in createFolderInput
		if err := api.Parse(r, &in); err != nil {
			return err
		}
		folder, err := s.CreateFolder(r.Context(), in.folder)
		if err != nil {
			return err
		}
		return api.Send(w, map[string]string{"folderPath": folder})
	})

	g.Get("/folders/download", func(w http.ResponseWriter, r *http.Request) error {
		f := api.Fields{}
		folder := folderField(f, "folderPath", query(r, "folderPath"), false)
		if err := f.Err(); err != nil {
			return err
		}
		z, err := s.FolderZip(r.Context(), folder)
		if err != nil {
			return err
		}
		h := w.Header()
		h.Set("Content-Type", "application/zip")
		h.Set("Content-Length", strconv.FormatInt(z.Size, 10))
		h.Set("Content-Disposition", "attachment; "+DispositionFileName(z.FileName))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store, no-transform")
		w.WriteHeader(http.StatusOK)
		if err := s.WriteZip(r.Context(), w, z); err != nil {
			// Headers are gone: cut the connection so the client sees a
			// failed download, not a corrupt archive.
			panic(http.ErrAbortHandler)
		}
		return nil
	})

	g.Delete("/folders/{folderPath...}", func(w http.ResponseWriter, r *http.Request) error {
		f := api.Fields{}
		raw := r.PathValue("folderPath")
		folder := folderField(f, "folderPath", &raw, true)
		if err := f.Err(); err != nil {
			return err
		}
		n, err := s.DeleteFolder(r.Context(), folder)
		if err != nil {
			return err
		}
		return api.Send(w, map[string]int{"deletedCount": n})
	})
}

// baseName returns the last segment of a key (the download's file name).
func baseName(key string) string { return key[strings.LastIndex(key, "/")+1:] }

// spooled is one uploaded file, held in a temp file until the whole form
// has been read and validated.
type spooled struct {
	name, contentType string
	file              *os.File
}

func isMaxBytes(err error) bool {
	var tooBig *http.MaxBytesError
	return errors.As(err, &tooBig)
}

// upload reads the multipart form (files may come before "folder", so
// each is spooled to a temp file), validates it as groot's
// uploadFilesSchema, then stores the files.
func (s *Service) upload(w http.ResponseWriter, r *http.Request) error {
	limit := s.opts.Config.Storage.MaxUploadBytes
	if r.ContentLength > limit {
		return tooLarge()
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	var files []spooled
	var fileErrors []string // per "file" entry: "" when fine
	defer func() {
		for _, f := range files {
			f.file.Close()
			os.Remove(f.file.Name())
		}
	}()
	var folderRaw *string

	mr, err := r.MultipartReader()
	switch {
	case errors.Is(err, http.ErrNotMultipart):
		// Not a multipart body: like groot, an empty form (or a urlencoded one).
		if err := r.ParseForm(); err != nil {
			if isMaxBytes(err) {
				return tooLarge()
			}
			return api.Validation("Invalid form body", nil)
		}
		if r.PostForm.Has("folder") {
			v := r.PostForm.Get("folder")
			folderRaw = &v
		}
		for range r.PostForm["file"] {
			fileErrors = append(fileErrors, "Input not instance of File")
		}
	case err != nil:
		return api.Validation("Invalid form body", nil)
	default:
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				if isMaxBytes(err) {
					return tooLarge()
				}
				return api.Validation("Invalid form body", nil)
			}
			_, params, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
			field := params["name"]
			name, isFile := params["filename"]
			if err := s.readPart(part, field, name, isFile, &files, &fileErrors, &folderRaw); err != nil {
				part.Close()
				return err
			}
			part.Close()
		}
	}

	f := api.Fields{}
	switch {
	case len(fileErrors) == 0:
		f.Add("file", "No file uploaded")
	case len(fileErrors) > MaxUploadFiles:
		f.Add("file", fmt.Sprintf("At most %d files per upload", MaxUploadFiles))
	}
	for i, msg := range fileErrors {
		if msg != "" {
			f.Add("file."+strconv.Itoa(i), msg)
		}
	}
	folder := folderField(f, "folder", folderRaw, false)
	if err := f.Err(); err != nil {
		return err
	}

	uploads := make([]Upload, len(files))
	for i, sp := range files {
		if _, err := sp.file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		uploads[i] = Upload{FilePath: folder + sp.name, Body: sp.file, ContentType: sp.contentType}
	}
	return api.Send(w, s.UploadFiles(r.Context(), uploads))
}

func (s *Service) readPart(part *multipart.Part, field, name string, isFile bool, files *[]spooled, fileErrors *[]string, folder **string) error {
	drain := func() error {
		_, err := io.Copy(io.Discard, part)
		if isMaxBytes(err) {
			return tooLarge()
		}
		if err != nil {
			return api.Validation("Invalid form body", nil)
		}
		return nil
	}
	switch {
	case field == "folder" && !isFile:
		b, err := io.ReadAll(io.LimitReader(part, api.MaxBodyBytes))
		if isMaxBytes(err) {
			return tooLarge()
		}
		if err != nil {
			return api.Validation("Invalid form body", nil)
		}
		v := string(b)
		*folder = &v
		return drain()
	case field != "file":
		return drain()
	case !isFile:
		*fileErrors = append(*fileErrors, "Input not instance of File")
		return drain()
	case name == "" || strings.Contains(name, "/") || !isSegment(name):
		*fileErrors = append(*fileErrors, "Invalid file name")
		return drain()
	case len(*fileErrors) >= MaxUploadFiles: // over the limit: count it, keep nothing
		*fileErrors = append(*fileErrors, "")
		return drain()
	}
	tmp, err := os.CreateTemp("", "groot-upload-*")
	if err != nil {
		return err
	}
	*files = append(*files, spooled{name: name, contentType: part.Header.Get("Content-Type"), file: tmp})
	*fileErrors = append(*fileErrors, "")
	if _, err := io.Copy(tmp, part); err != nil {
		if isMaxBytes(err) {
			return tooLarge()
		}
		return api.Validation("Invalid form body", nil)
	}
	return nil
}

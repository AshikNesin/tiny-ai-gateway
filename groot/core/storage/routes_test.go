package storage

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/ratelimit"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/schema"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

type harness struct {
	srv     *httptest.Server
	adapter Adapter
	token   string
	base    string // the temp dir holding the uploads root (Local)
}

type setup struct {
	maxUpload int64
	limits    func(c *config.Config) *ratelimit.Set
}

// newHarness serves the storage routes over a, behind a real session
// guard (SQLite users table, a signed-in admin).
func newHarness(t *testing.T, a Adapter, s setup) *harness {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "storage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	env := config.Env{Mode: "test", JWTSecret: strings.Repeat("s", 32)}
	cfg := config.Default(env)
	cfg.Auth.PasswordIterations = 1000
	if s.maxUpload > 0 {
		cfg.Storage.MaxUploadBytes = s.maxUpload
	}
	authSvc := auth.New(db, env, &cfg, nil, nil)
	u, err := authSvc.SetupFirstUser(context.Background(), auth.CreateUserInput{Email: "ada@example.com", Password: "secret1"})
	if err != nil {
		t.Fatal(err)
	}
	signIn, err := authSvc.StartSession(context.Background(), httptest.NewRecorder(), u)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Adapter: a, Config: &cfg, RequireSession: authSvc.RequireSession}
	if s.limits != nil {
		opts.Limits = s.limits(&cfg)
	}
	rt := api.NewRouter(http.NewServeMux()).Group("/api/v1")
	New(opts).Register(rt)
	srv := httptest.NewServer(rt.Mux())
	t.Cleanup(srv.Close)
	return &harness{srv: srv, adapter: a, token: signIn.Token}
}

// both runs fn against the routes over Memory and over Local.
func both(t *testing.T, s setup, fn func(t *testing.T, h *harness)) {
	adapters(t, func(t *testing.T, a Adapter) { fn(t, newHarness(t, a, s)) })
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   struct {
		Code    string              `json:"code"`
		Message string              `json:"message"`
		Details map[string][]string `json:"details"`
	} `json:"error"`
}

type response struct {
	status int
	header http.Header
	raw    []byte
	env    envelope
}

func (h *harness) request(t *testing.T, method, path string, body io.Reader, contentType string, auth bool) response {
	t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	r := response{status: res.StatusCode, header: res.Header}
	r.raw, _ = io.ReadAll(res.Body)
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(r.raw, &r.env); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, r.raw, err)
		}
	}
	return r
}

func (h *harness) get(t *testing.T, path string) response {
	return h.request(t, "GET", path, nil, "", true)
}

func (h *harness) json(t *testing.T, method, path, body string) response {
	return h.request(t, method, path, strings.NewReader(body), "application/json", true)
}

type part struct {
	field, filename, contentType, body string
	text                               bool // a plain field, not a file
}

func file(name, contentType, body string) part {
	return part{field: "file", filename: name, contentType: contentType, body: body}
}

func field(name, value string) part { return part{field: name, body: value, text: true} }

func form(t *testing.T, parts ...part) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		hdr := textproto.MIMEHeader{}
		if p.text {
			hdr.Set("Content-Disposition", `form-data; name="`+p.field+`"`)
		} else {
			// Written by hand: CreateFormFile would escape nothing, but this
			// keeps the raw filename (slashes included) as a browser sends it.
			hdr.Set("Content-Disposition", `form-data; name="`+p.field+`"; filename="`+p.filename+`"`)
			hdr.Set("Content-Type", p.contentType)
		}
		w, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, p.body)
	}
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func (h *harness) upload(t *testing.T, parts ...part) response {
	t.Helper()
	body, ct := form(t, parts...)
	return h.request(t, "POST", "/api/v1/storage/files/upload", body, ct, true)
}

func decode[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.env.Data, &v); err != nil {
		t.Fatalf("data %s: %v", r.env.Data, err)
	}
	return v
}

func wantError(t *testing.T, r response, status int, code, message string, details map[string][]string) {
	t.Helper()
	if r.status != status || r.env.Success || r.env.Error.Code != code || r.env.Error.Message != message {
		t.Fatalf("got %d %s %q (%s), want %d %s %q", r.status, r.env.Error.Code, r.env.Error.Message, r.raw, status, code, message)
	}
	if details != nil && !reflect.DeepEqual(r.env.Error.Details, details) {
		t.Fatalf("details = %v, want %v", r.env.Error.Details, details)
	}
}

func TestUploadListDownloadRenameDelete(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		// The shell appends the files first and "folder" last.
		r := h.upload(t, file("hello.txt", "text/plain", "hello groot"), file("b.txt", "text/plain", "bb"), field("folder", "docs/"))
		if r.status != 200 {
			t.Fatalf("upload = %d %s", r.status, r.raw)
		}
		if string(r.env.Data) != `{"uploadedFiles":["docs/hello.txt","docs/b.txt"],"failedFiles":[]}` {
			t.Fatalf("upload data = %s", r.env.Data)
		}

		root := decode[[]map[string]any](t, h.get(t, "/api/v1/storage/files"))
		want := []map[string]any{{"key": "docs/", "name": "docs", "size": float64(0), "lastModified": nil, "isDirectory": true}}
		if !reflect.DeepEqual(root, want) {
			t.Fatalf("root = %v", root)
		}

		docs := decode[[]FileInfo](t, h.get(t, "/api/v1/storage/files?folder=docs"))
		if len(docs) != 2 || docs[0].Key != "docs/b.txt" || docs[1].Name != "hello.txt" || docs[1].Size != 11 || docs[1].IsDirectory {
			t.Fatalf("docs = %+v", docs)
		}
		if docs[1].LastModified == nil || len(*docs[1].LastModified) != len("2026-01-02T03:04:05.000Z") || !strings.HasSuffix(*docs[1].LastModified, "Z") {
			t.Fatalf("lastModified = %v", docs[1].LastModified)
		}

		d := h.get(t, "/api/v1/storage/files/download?filePath=docs/hello.txt")
		if d.status != 200 || string(d.raw) != "hello groot" {
			t.Fatalf("download = %d %q", d.status, d.raw)
		}
		if ct := d.header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Fatalf("content type %q", ct)
		}
		if cd := d.header.Get("Content-Disposition"); cd != `inline; filename="hello.txt"` {
			t.Fatalf("disposition %q", cd)
		}
		if d.header.Get("X-Content-Type-Options") != "nosniff" || d.header.Get("Content-Length") != "11" {
			t.Fatalf("headers %v", d.header)
		}

		r = h.json(t, "PUT", "/api/v1/storage/files/rename", `{"oldPath":"docs/hello.txt","newPath":"docs/hi.txt"}`)
		if r.status != 200 || string(r.env.Data) != `{"newPath":"docs/hi.txt"}` {
			t.Fatalf("rename = %d %s", r.status, r.raw)
		}
		wantError(t, h.json(t, "PUT", "/api/v1/storage/files/rename", `{"oldPath":"docs/hello.txt","newPath":"x.txt"}`),
			404, "NOT_FOUND", "Source file not found: docs/hello.txt", nil)

		r = h.json(t, "DELETE", "/api/v1/storage/files", `{"filePaths":["docs/hi.txt","docs/never-existed.txt"]}`)
		if r.status != 204 || len(r.raw) != 0 {
			t.Fatalf("delete = %d %q", r.status, r.raw)
		}
		wantError(t, h.get(t, "/api/v1/storage/files/download?filePath=docs/hi.txt"), 404, "NOT_FOUND", "File not found: docs/hi.txt", nil)
	})
}

func TestRenameOntoItselfKeepsTheFile(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		put(t, h.adapter, "same/keep.txt", "keep me", "")
		if r := h.json(t, "PUT", "/api/v1/storage/files/rename", `{"oldPath":"same/keep.txt","newPath":"same/keep.txt"}`); r.status != 200 {
			t.Fatalf("rename = %d %s", r.status, r.raw)
		}
		if _, err := h.adapter.Head(context.Background(), "same/keep.txt"); err != nil {
			t.Fatalf("file gone: %v", err)
		}
		wantError(t, h.json(t, "PUT", "/api/v1/storage/files/rename", `{"oldPath":"same/none.txt","newPath":"same/none.txt"}`),
			404, "NOT_FOUND", "Source file not found: same/none.txt", nil)
	})
}

func TestEveryRouteRequiresASession(t *testing.T) {
	h := newHarness(t, NewMemory(nil), setup{})
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/v1/storage/files"},
		{"POST", "/api/v1/storage/files/upload"},
		{"GET", "/api/v1/storage/files/download?filePath=a.txt"},
		{"DELETE", "/api/v1/storage/files"},
		{"PUT", "/api/v1/storage/files/rename"},
		{"POST", "/api/v1/storage/folders"},
		{"GET", "/api/v1/storage/folders/download"},
		{"DELETE", "/api/v1/storage/folders/docs"},
	} {
		r := h.request(t, rt.method, rt.path, nil, "", false)
		if r.status != 401 || r.env.Error.Code != "SESSION_INVALID" {
			t.Errorf("%s %s = %d %s", rt.method, rt.path, r.status, r.raw)
		}
	}
}

func TestDownloadServesActiveContentAsAnAttachment(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		put(t, h.adapter, "active/x.svg", "<svg onload=alert(1)/>", "image/svg+xml")
		d := h.get(t, "/api/v1/storage/files/download?filePath=active/x.svg")
		if cd := d.header.Get("Content-Disposition"); cd != `attachment; filename="x.svg"` {
			t.Fatalf("disposition %q", cd)
		}
		if d.header.Get("Content-Type") != "image/svg+xml" || d.header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("headers %v", d.header)
		}

		put(t, h.adapter, "intl/résumé.pdf", "%PDF", "application/pdf")
		d = h.get(t, "/api/v1/storage/files/download?filePath=intl/r%C3%A9sum%C3%A9.pdf")
		if cd := d.header.Get("Content-Disposition"); cd != `inline; filename="download"; filename*=UTF-8''r%C3%A9sum%C3%A9.pdf` {
			t.Fatalf("disposition %q", cd)
		}
	})
}

func TestUploadValidation(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		wantError(t, h.upload(t, field("folder", "docs/")), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"file": {"No file uploaded"}})
		wantError(t, h.upload(t, file("sub/x.txt", "text/plain", "x")), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"file.0": {"Invalid file name"}})
		wantError(t, h.upload(t, file("ok.txt", "text/plain", "x"), file("..", "text/plain", "x")), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"file.1": {"Invalid file name"}})
		wantError(t, h.upload(t, file("x.txt", "text/plain", "x"), field("folder", "../escape")), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folder": {"Invalid folder path"}})
		wantError(t, h.upload(t, file("x.txt", "text/plain", "x"), field("folder", "a//b")), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folder": {"Invalid folder path"}})
		wantError(t, h.request(t, "POST", "/api/v1/storage/files/upload", strings.NewReader(`{}`), "application/json", true),
			400, "VALIDATION_ERROR", "Validation failed", map[string][]string{"file": {"No file uploaded"}})

		var many []part
		for i := 0; i < 51; i++ {
			many = append(many, file("f"+strconv.Itoa(i)+".txt", "text/plain", "x"))
		}
		wantError(t, h.upload(t, many...), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"file": {"At most 50 files per upload"}})

		// Nothing was stored by any refused upload.
		if page, _ := h.adapter.List(context.Background(), ListOptions{}); len(page.Objects) != 0 {
			t.Fatalf("stored %v", keys(page.Objects))
		}

		// Surrounding slashes on the folder are optional.
		r := h.upload(t, file("a.txt", "text/plain", "a"), field("folder", "/bulk/inner"))
		if string(r.env.Data) != `{"uploadedFiles":["bulk/inner/a.txt"],"failedFiles":[]}` {
			t.Fatalf("upload = %d %s", r.status, r.raw)
		}
	})
}

func TestPathsThatEscapeAreRefused(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		wantError(t, h.get(t, "/api/v1/storage/files/download?filePath=../secret"), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"filePath": {"Invalid file path"}})
		wantError(t, h.get(t, "/api/v1/storage/files/download?filePath=docs/../../etc/passwd"), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"filePath": {"Invalid file path"}})
		wantError(t, h.get(t, "/api/v1/storage/files/download"), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"filePath": {"Invalid input: expected string, received undefined"}})
		wantError(t, h.get(t, "/api/v1/storage/files?folder=a/../b"), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folder": {"Invalid folder path"}})
		wantError(t, h.get(t, "/api/v1/storage/folders/download?folderPath=.."), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folderPath": {"Invalid folder path"}})
		wantError(t, h.json(t, "PUT", "/api/v1/storage/files/rename", `{"oldPath":"a.txt","newPath":"/b.txt"}`), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"newPath": {"Invalid file path"}})
		wantError(t, h.json(t, "PUT", "/api/v1/storage/files/rename", `{"oldPath":"a.txt","newPath":"../../b.txt"}`), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"newPath": {"Invalid file path"}})
		wantError(t, h.json(t, "DELETE", "/api/v1/storage/files", `{"filePaths":["ok.txt","../x",""]}`), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"filePaths.1": {"Invalid file path"}, "filePaths.2": {"File path is required", "Invalid file path"}})
		wantError(t, h.json(t, "DELETE", "/api/v1/storage/files", `{"filePaths":[]}`), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"filePaths": {"At least one file path is required"}})
		wantError(t, h.request(t, "DELETE", "/api/v1/storage/folders/..%2F..", nil, "", true), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folderPath": {"Invalid folder path"}})
	})
}

func TestLocalRoutesNeverTouchFilesOutsideTheRoot(t *testing.T) {
	base := t.TempDir()
	secret := filepath.Join(base, "secret.txt")
	if err := os.WriteFile(secret, []byte("keep out"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := NewLocal(filepath.Join(base, "uploads"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h := newHarness(t, l, setup{})

	if r := h.get(t, "/api/v1/storage/files/download?filePath=..%2Fsecret.txt"); r.status != 400 || strings.Contains(string(r.raw), "keep out") {
		t.Fatalf("download escaped: %d %s", r.status, r.raw)
	}
	if r := h.json(t, "DELETE", "/api/v1/storage/files", `{"filePaths":["../secret.txt"]}`); r.status != 400 {
		t.Fatalf("delete escaped: %d %s", r.status, r.raw)
	}
	// A bare ".." segment never reaches the handler: ServeMux cleans the path.
	if r := h.request(t, "DELETE", "/api/v1/storage/folders/..", nil, "", true); r.status < 400 {
		t.Fatalf("folder delete escaped: %d %s", r.status, r.raw)
	}
	if r := h.upload(t, file("x.txt", "text/plain", "x"), field("folder", "..")); r.status != 400 {
		t.Fatalf("upload escaped: %d %s", r.status, r.raw)
	}
	if b, err := os.ReadFile(secret); err != nil || string(b) != "keep out" {
		t.Fatalf("secret touched: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(base, "x.txt")); !os.IsNotExist(err) {
		t.Fatalf("upload landed outside the root: %v", err)
	}
}

func TestUploadSizeLimit(t *testing.T) {
	both(t, setup{maxUpload: 1024}, func(t *testing.T, h *harness) {
		ok := h.upload(t, file("small.txt", "text/plain", strings.Repeat("s", 100)))
		if ok.status != 200 {
			t.Fatalf("small upload = %d %s", ok.status, ok.raw)
		}

		// A declared Content-Length over the limit.
		wantError(t, h.upload(t, file("big.txt", "text/plain", strings.Repeat("b", 2000))), 413, "PAYLOAD_TOO_LARGE", "Payload Too Large", nil)

		// A chunked body (no Content-Length) is counted as it arrives.
		body, ct := form(t, file("big.txt", "text/plain", strings.Repeat("b", 2000)))
		r := h.request(t, "POST", "/api/v1/storage/files/upload", io.MultiReader(body), ct, true)
		wantError(t, r, 413, "PAYLOAD_TOO_LARGE", "Payload Too Large", nil)

		if _, err := h.adapter.Head(context.Background(), "big.txt"); err == nil {
			t.Fatal("a refused upload was stored")
		}
	})
}

func TestFolders(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		r := h.json(t, "POST", "/api/v1/storage/folders", `{"folderPath":"archive/2025"}`)
		if r.status != 200 || string(r.env.Data) != `{"folderPath":"archive/2025/"}` {
			t.Fatalf("create = %d %s", r.status, r.raw)
		}
		if _, err := h.adapter.Head(context.Background(), "archive/2025/.keep"); err != nil {
			t.Fatalf("marker: %v", err)
		}
		wantError(t, h.json(t, "POST", "/api/v1/storage/folders", `{"folderPath":"/"}`), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folderPath": {"Folder path is required"}})
		wantError(t, h.json(t, "POST", "/api/v1/storage/folders", `{}`), 400, "VALIDATION_ERROR", "Validation failed",
			map[string][]string{"folderPath": {"Invalid input: expected string, received undefined"}})

		put(t, h.adapter, "archive/2025/report.txt", "r", "")
		put(t, h.adapter, "archive/2025-old/kept.txt", "k", "")
		r = h.request(t, "DELETE", "/api/v1/storage/folders/archive%2F2025", nil, "", true)
		if r.status != 200 || string(r.env.Data) != `{"deletedCount":2}` {
			t.Fatalf("delete = %d %s", r.status, r.raw)
		}
		if _, err := h.adapter.Head(context.Background(), "archive/2025/report.txt"); err == nil {
			t.Fatal("report survived")
		}
		if _, err := h.adapter.Head(context.Background(), "archive/2025-old/kept.txt"); err != nil {
			t.Fatalf("sibling folder deleted: %v", err)
		}
		// An unescaped path with slashes works too.
		put(t, h.adapter, "x/y/z.txt", "z", "")
		if r := h.request(t, "DELETE", "/api/v1/storage/folders/x/y", nil, "", true); string(r.env.Data) != `{"deletedCount":1}` {
			t.Fatalf("delete x/y = %s", r.raw)
		}
	})
}

type zipMember struct{ name, body string }

func readZip(t *testing.T, b []byte) []zipMember {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	var out []zipMember
	for _, f := range zr.File {
		if f.Method != zip.Store {
			t.Fatalf("%s is not stored", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc) // checks the CRC
		rc.Close()
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		out = append(out, zipMember{f.Name, string(body)})
	}
	return out
}

func TestFolderDownload(t *testing.T) {
	both(t, setup{}, func(t *testing.T, h *harness) {
		put(t, h.adapter, "work/docs/a.txt", "alpha", "")
		put(t, h.adapter, "work/docs/sub/b.txt", "beta ✓", "")
		put(t, h.adapter, "work/docs/empty/.keep", "", "")
		put(t, h.adapter, "work/docs/zero.txt", "", "")
		put(t, h.adapter, "work/other.txt", "not in the folder", "")

		r := h.get(t, "/api/v1/storage/folders/download?folderPath=work/docs")
		if r.status != 200 || r.header.Get("Content-Type") != "application/zip" {
			t.Fatalf("download = %d %v", r.status, r.header)
		}
		if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="docs.zip"` {
			t.Fatalf("disposition %q", cd)
		}
		if r.header.Get("Content-Length") != strconv.Itoa(len(r.raw)) || r.header.Get("Cache-Control") != "no-store, no-transform" {
			t.Fatalf("length %s for %d bytes; cache %q", r.header.Get("Content-Length"), len(r.raw), r.header.Get("Cache-Control"))
		}
		want := []zipMember{{"docs/a.txt", "alpha"}, {"docs/empty/", ""}, {"docs/sub/b.txt", "beta ✓"}, {"docs/zero.txt", ""}}
		if got := readZip(t, r.raw); !reflect.DeepEqual(got, want) {
			t.Fatalf("members = %v", got)
		}

		r = h.get(t, "/api/v1/storage/folders/download")
		if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="storage.zip"` {
			t.Fatalf("whole bucket disposition %q", cd)
		}
		if got := readZip(t, r.raw); len(got) != 5 || got[4].name != "work/other.txt" {
			t.Fatalf("whole bucket = %v", got)
		}

		wantError(t, h.get(t, "/api/v1/storage/folders/download?folderPath=nope"), 404, "NOT_FOUND", "Folder not found: nope/", nil)
	})
}

func TestZipSizeIsExactAndLimited(t *testing.T) {
	// The most entries a classic ZIP holds: archive/zip adds its ZIP64 end
	// record at exactly this count, and ZipSize must count it.
	entries := make([]ZipEntry, MaxZipEntries)
	for i := range entries {
		entries[i] = ZipEntry{Name: "d" + strconv.Itoa(i) + "/"}
	}
	size, err := ZipSize(entries)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := ZipWrite(&buf, entries, nil); err != nil {
		t.Fatal(err)
	}
	if int64(buf.Len()) != size {
		t.Fatalf("ZipSize = %d, wrote %d", size, buf.Len())
	}

	// One file of 3 bytes named "a.txt", modified 2026: headers 30+46, the
	// name and a 9-byte timestamp twice (2*(5+9)), 3 bytes, a 16-byte data
	// descriptor and the 22-byte end record = 145.
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	one := []ZipEntry{{Name: "a.txt", Size: 3, LastModified: &at}}
	if n, _ := ZipSize(one); n != 145 {
		t.Fatalf("ZipSize(one) = %d", n)
	}

	_, err = ZipSize(append(entries, ZipEntry{Name: "one-too-many/"}))
	if err == nil || err.Error() != "A ZIP holds at most 65535 entries" {
		t.Fatalf("too many: %v", err)
	}
}

func TestZipWriteRefusesAFileThatChangedSize(t *testing.T) {
	entries := []ZipEntry{{Name: "a.txt", Size: 3}}
	err := ZipWrite(io.Discard, entries, func(ZipEntry) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("longer than three")), nil
	})
	if err == nil || !strings.Contains(err.Error(), "a.txt grew") {
		t.Fatalf("grew: %v", err)
	}
	err = ZipWrite(io.Discard, entries, func(ZipEntry) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("ab")), nil
	})
	if err == nil || !strings.Contains(err.Error(), "a.txt shrank") {
		t.Fatalf("shrank: %v", err)
	}
}

func TestRateLimits(t *testing.T) {
	limits := func(c *config.Config) *ratelimit.Set {
		c.RateLimits.Storage = config.RateLimitWindow{Window: time.Minute, Max: 3}
		c.RateLimits.Upload = config.RateLimitWindow{Window: time.Minute, Max: 1}
		return ratelimit.NewSet(c, nil, ratelimit.NewMemory(nil))
	}
	h := newHarness(t, NewMemory(nil), setup{limits: limits})

	if r := h.upload(t, file("a.txt", "text/plain", "a")); r.status != 200 {
		t.Fatalf("first upload = %d %s", r.status, r.raw)
	}
	r := h.upload(t, file("b.txt", "text/plain", "b"))
	if r.status != 429 || r.env.Error.Code != "UPLOAD_RATE_LIMIT_EXCEEDED" {
		t.Fatalf("second upload = %d %s", r.status, r.raw)
	}
	// Both uploads counted against the storage window too: one call left.
	if r := h.get(t, "/api/v1/storage/files"); r.status != 200 {
		t.Fatalf("list = %d %s", r.status, r.raw)
	}
	r = h.get(t, "/api/v1/storage/files")
	if r.status != 429 || r.env.Error.Code != "RATE_LIMIT_EXCEEDED" {
		t.Fatalf("over the storage limit = %d %s", r.status, r.raw)
	}
}

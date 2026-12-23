package googledrive

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

type fakeFile struct {
	id      string
	name    string
	parent  string
	folder  bool
	content []byte
	modTime time.Time
}

type fakeUpload struct {
	parent  string
	name    string
	fileID  string
	content []byte
	// partialDone tracks whether partialAckBytes was already injected once for this upload.
	partialInjected bool
}

type fakeDrive struct {
	mu      sync.Mutex
	files   map[string]*fakeFile
	uploads map[string]*fakeUpload
	nextID  int
	base    string

	// 可选行为开关与观测字段（用于测试边界情况）。
	ignoreRange       bool
	badContentRange   string
	partialAckBytes   int64
	finalStatus308    bool
	abortStatus       int
	folderCreateDelay time.Duration
	uploadDelay       time.Duration

	lastMultipartContentType   string
	lastMultipartContentLength int64
	lastMultipartMetaRaw       string
	lastUploadMethod           string
	folderCreates              map[string]int
}

func newFakeDrive() *fakeDrive {
	return &fakeDrive{
		files:         map[string]*fakeFile{},
		uploads:       map[string]*fakeUpload{},
		abortStatus:   499,
		folderCreates: map[string]int{},
	}
}

func (f *fakeDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" && !strings.Contains(r.URL.Path, "/upload/session/") {
		http.Error(w, `{"error":{"message":"login required","status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/about":
		_, _ = w.Write([]byte(`{"user":{"emailAddress":"user@example.com"}}`))
	case r.Method == http.MethodGet && r.URL.Path == "/files":
		f.list(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/files" && r.URL.Query().Get("uploadType") == "multipart":
		f.handleMultipart(w, r, "")
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/files/") && r.URL.Query().Get("uploadType") == "multipart":
		id := strings.TrimPrefix(r.URL.Path, "/files/")
		f.handleMultipart(w, r, id)
	case r.Method == http.MethodPost && r.URL.Path == "/files" && r.URL.Query().Get("uploadType") == "resumable":
		f.startUpload(w, r, "")
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/files/") && r.URL.Query().Get("uploadType") == "resumable":
		id := strings.TrimPrefix(r.URL.Path, "/files/")
		f.startUpload(w, r, id)
	case r.Method == http.MethodPost && r.URL.Path == "/files":
		f.createFolder(w, r)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/session/"):
		f.receive(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/upload/session/"):
		id := strings.TrimPrefix(r.URL.Path, "/upload/session/")
		f.mu.Lock()
		delete(f.uploads, id)
		status := f.abortStatus
		f.mu.Unlock()
		if status == 0 {
			status = http.StatusNoContent
		}
		w.WriteHeader(status)
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/files/") && r.URL.Query().Get("alt") == "media":
		f.download(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/files/"):
		id := strings.TrimPrefix(r.URL.Path, "/files/")
		f.mu.Lock()
		delete(f.files, id)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeDrive) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	parent := unescapeQuery(betweenEscaped(query, "'", "' in parents"))
	name := unescapeQuery(betweenEscaped(query, "name = '", "'"))
	f.mu.Lock()
	defer f.mu.Unlock()
	var files []map[string]any
	for _, file := range f.files {
		if file.parent != parent {
			continue
		}
		if name != "" && file.name != name {
			continue
		}
		item := map[string]any{
			"id":           file.id,
			"name":         file.name,
			"modifiedTime": file.modTime.UTC().Format(time.RFC3339),
		}
		if file.folder {
			item["mimeType"] = folderMime
		} else {
			item["mimeType"] = "application/octet-stream"
			item["size"] = strconv.Itoa(len(file.content))
		}
		files = append(files, item)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
}

func (f *fakeDrive) createFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	parent := "root"
	if len(body.Parents) > 0 {
		parent = body.Parents[0]
	}
	f.mu.Lock()
	delay := f.folderCreateDelay
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	f.mu.Lock()
	f.nextID++
	id := fmt.Sprintf("folder-%d", f.nextID)
	f.files[id] = &fakeFile{id: id, name: body.Name, parent: parent, folder: true, modTime: time.Now()}
	f.folderCreates[parent+"/"+body.Name]++
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": body.Name, "mimeType": folderMime})
}

func (f *fakeDrive) handleMultipart(w http.ResponseWriter, r *http.Request, existingID string) {
	ct := r.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "multipart/related" || params["boundary"] == "" {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"expected multipart/related"}}`, http.StatusBadRequest)
		return
	}
	if r.ContentLength <= 0 {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"content-length required"}}`, http.StatusBadRequest)
		return
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	metaPart, err := mr.NextPart()
	if err != nil {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"missing metadata part"}}`, http.StatusBadRequest)
		return
	}
	if !strings.HasPrefix(strings.ToLower(metaPart.Header.Get("Content-Type")), "application/json") {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"metadata must be json"}}`, http.StatusBadRequest)
		return
	}
	metaBytes, err := io.ReadAll(metaPart)
	if err != nil {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"read metadata failed"}}`, http.StatusBadRequest)
		return
	}
	var meta struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil || meta.Name == "" {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"invalid json metadata"}}`, http.StatusBadRequest)
		return
	}
	if existingID != "" && len(meta.Parents) > 0 {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"parents not allowed on PATCH"}}`, http.StatusBadRequest)
		return
	}
	mediaPart, err := mr.NextPart()
	if err != nil {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"missing media part"}}`, http.StatusBadRequest)
		return
	}
	content, err := io.ReadAll(mediaPart)
	if err != nil {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"read media failed"}}`, http.StatusBadRequest)
		return
	}
	if _, err := mr.NextPart(); err != io.EOF {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"unexpected extra part"}}`, http.StatusBadRequest)
		return
	}

	f.mu.Lock()
	f.lastMultipartContentType = ct
	f.lastMultipartContentLength = r.ContentLength
	f.lastMultipartMetaRaw = string(metaBytes)
	f.lastUploadMethod = r.Method
	parent := "root"
	if len(meta.Parents) > 0 {
		parent = meta.Parents[0]
	}
	fileID := existingID
	if fileID != "" {
		if old := f.files[fileID]; old != nil {
			parent = old.parent
		}
	} else {
		f.nextID++
		fileID = fmt.Sprintf("file-%d", f.nextID)
	}
	f.files[fileID] = &fakeFile{
		id:      fileID,
		name:    meta.Name,
		parent:  parent,
		content: content,
		modTime: time.Now(),
	}
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": fileID, "name": meta.Name, "size": strconv.Itoa(len(content))})
}

func (f *fakeDrive) startUpload(w http.ResponseWriter, r *http.Request, existing string) {
	var body struct {
		Name    string   `json:"name"`
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if existing != "" && len(body.Parents) > 0 {
		http.Error(w, `{"error":{"status":"INVALID_ARGUMENT","message":"parents not allowed on PATCH"}}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	parent := "root"
	if existing != "" {
		if old := f.files[existing]; old != nil {
			parent = old.parent
		}
	} else if len(body.Parents) > 0 {
		parent = body.Parents[0]
	}
	f.nextID++
	id := fmt.Sprintf("up-%d", f.nextID)
	f.uploads[id] = &fakeUpload{parent: parent, name: body.Name, fileID: existing}
	f.lastUploadMethod = r.Method
	base := f.base
	f.mu.Unlock()
	w.Header().Set("Location", strings.TrimRight(base, "/")+"/upload/session/"+id)
	w.WriteHeader(http.StatusOK)
}

func (f *fakeDrive) receive(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/upload/session/")
	f.mu.Lock()
	upload := f.uploads[id]
	delay := f.uploadDelay
	f.mu.Unlock()
	if upload == nil {
		http.NotFound(w, r)
		return
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if r.Header.Get("Content-Range") == "bytes */*" {
		f.mu.Lock()
		next := int64(len(upload.content))
		f.mu.Unlock()
		if next == 0 {
			w.Header().Set("Range", "")
		} else {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", next-1))
		}
		w.WriteHeader(308)
		return
	}
	start, end, total, ok := parseContentRange(r.Header.Get("Content-Range"))
	if !ok {
		http.Error(w, "bad range", http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if int64(len(body)) != end-start+1 {
		http.Error(w, "length mismatch", http.StatusBadRequest)
		return
	}

	f.mu.Lock()
	curLen := int64(len(upload.content))
	if start > curLen {
		f.mu.Unlock()
		http.Error(w, "range gap", http.StatusBadRequest)
		return
	}
	// 处理重复段 / 重叠段：忽略已提交前缀，仅追加新后缀。
	if end+1 > curLen {
		appendStart := curLen - start
		toAppend := body[appendStart:]
		if f.partialAckBytes > 0 && !upload.partialInjected && int64(len(toAppend)) > f.partialAckBytes {
			upload.partialInjected = true
			toAppend = toAppend[:f.partialAckBytes]
		}
		upload.content = append(upload.content, toAppend...)
	}
	got := int64(len(upload.content))
	final308 := f.finalStatus308
	if got < total || final308 {
		f.mu.Unlock()
		if got > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", got-1))
		}
		w.WriteHeader(308)
		return
	}
	content := append([]byte(nil), upload.content...)
	f.nextID++
	fileID := upload.fileID
	if fileID == "" {
		fileID = fmt.Sprintf("file-%d", f.nextID)
	}
	f.files[fileID] = &fakeFile{
		id: fileID, name: upload.name, parent: upload.parent, content: content, modTime: time.Now(),
	}
	delete(f.uploads, id)
	f.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": fileID, "name": upload.name, "size": strconv.Itoa(len(content))})
}

func (f *fakeDrive) download(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/files/")
	f.mu.Lock()
	file := f.files[id]
	ignoreRange := f.ignoreRange
	badCR := f.badContentRange
	f.mu.Unlock()
	if file == nil || file.folder {
		http.NotFound(w, r)
		return
	}
	rangeHdr := strings.TrimSpace(r.Header.Get("Range"))
	if rangeHdr == "" || ignoreRange {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(file.content)
		return
	}
	start, end, hasEnd, ok := parseHTTPRange(rangeHdr)
	if !ok {
		http.Error(w, "invalid range", http.StatusBadRequest)
		return
	}
	total := int64(len(file.content))
	if total == 0 || start >= total {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if !hasEnd || end >= total {
		end = total - 1
	}
	if end < start {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if badCR != "" {
		w.Header().Set("Content-Range", badCR)
	} else {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(file.content[start : end+1])
}

func parseHTTPRange(header string) (start, end int64, hasEnd, ok bool) {
	if !strings.HasPrefix(header, "bytes=") {
		return 0, 0, false, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	sText, eText, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, false, false
	}
	var err error
	start, err = strconv.ParseInt(strings.TrimSpace(sText), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false, false
	}
	eText = strings.TrimSpace(eText)
	if eText == "" {
		return start, 0, false, true
	}
	end, err = strconv.ParseInt(eText, 10, 64)
	if err != nil || end < 0 {
		return 0, 0, false, false
	}
	return start, end, true, true
}

func parseContentRange(header string) (start, end, total int64, ok bool) {
	header = strings.TrimPrefix(strings.TrimSpace(header), "bytes ")
	left, totalText, found := strings.Cut(header, "/")
	if !found {
		return 0, 0, 0, false
	}
	startText, endText, found := strings.Cut(left, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err error
	start, err = strconv.ParseInt(startText, 10, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	end, err = strconv.ParseInt(endText, 10, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	total, err = strconv.ParseInt(totalText, 10, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

func betweenEscaped(text, start, end string) string {
	i := strings.Index(text, start)
	if i < 0 {
		return ""
	}
	s := text[i+len(start):]
	for pos := 0; pos < len(s); pos++ {
		if s[pos] == '\\' && pos+1 < len(s) {
			pos++
			continue
		}
		if strings.HasPrefix(s[pos:], end) {
			return s[:pos]
		}
	}
	return ""
}

func unescapeQuery(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func startFake(t interface {
	Helper()
	Cleanup(func())
	Fatalf(string, ...any)
}) (*Driver, *fakeDrive) {
	t.Helper()
	fake := newFakeDrive()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	fake.base = server.URL
	driver, err := NewWithTokenProvider("google", storage.Options{
		Type: DriverType,
		Settings: map[string]any{
			apiBaseSetting:    server.URL,
			uploadBaseSetting: server.URL,
		},
	}, NewStaticTokenProvider("token", time.Hour))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return driver.(*Driver), fake
}

func readAllClose(rc io.ReadCloser) ([]byte, error) {
	defer rc.Close()
	return io.ReadAll(rc)
}

func assertNoSecretLeak(text string, secrets ...string) error {
	for _, s := range secrets {
		if strings.Contains(text, s) {
			return fmt.Errorf("leaked secret %q in %q", s, text)
		}
	}
	return nil
}

func makePatternBytes(size int) []byte {
	out := make([]byte, size)
	for i := range out {
		out[i] = byte((i*31 + 17) & 0xff)
	}
	return out
}

func unusedBufCheck(b []byte) bool { return bytes.Equal(b, b) }

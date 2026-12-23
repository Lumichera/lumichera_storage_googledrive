package googledrive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

const maxPartialAckRetries = 8

func (d *Driver) PutStream(ctx context.Context, key string, r io.Reader, size int64) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("%w: googledrive: stream key is empty", storage.ErrInvalidRequest)
	}
	if r == nil {
		return fmt.Errorf("%w: googledrive: stream source is nil", storage.ErrInvalidRequest)
	}
	if size < 0 {
		return fmt.Errorf("%w: googledrive: stream size is required", storage.ErrInvalidRequest)
	}
	return d.uploadObject(ctx, key, r, size)
}

func (d *Driver) uploadObject(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if size < 0 {
		staged, err := stageUnknown(ctx, r)
		if err != nil {
			return err
		}
		defer staged.cleanup()
		r, size = staged.reader, staged.size
	}
	if size <= simpleUploadMaxSize {
		return d.simpleUpload(ctx, key, r, size)
	}
	return d.sessionUpload(ctx, key, r, size)
}

func (d *Driver) simpleUpload(ctx context.Context, key string, r io.Reader, size int64) error {
	parentID, name, existingID, err := d.prepareUpload(ctx, key)
	if err != nil {
		return err
	}
	body, contentType, contentLen, err := multipartRelatedBody(ctx, name, parentID, existingID != "", r, size)
	if err != nil {
		return err
	}
	endpoint := d.client.uploadBase + "/files?uploadType=multipart"
	method := http.MethodPost
	if existingID != "" {
		endpoint = d.client.uploadBase + "/files/" + existingID + "?uploadType=multipart"
		method = http.MethodPatch
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return fmt.Errorf("googledrive: build simple upload: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = contentLen
	if err := d.client.authorize(ctx, req); err != nil {
		return err
	}
	resp, err := d.client.http.Do(req)
	if err != nil {
		if bodyErr := exactReaderErr(body); bodyErr != nil {
			return bodyErr
		}
		return wrapTransportError(ctx, "simple upload", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return classifyStatus(&apiResponse{status: resp.StatusCode, header: resp.Header, body: payload})
}

type multipartRelatedStream struct {
	reader      io.Reader
	exactReader *exactSizeReader
}

func (m *multipartRelatedStream) Read(p []byte) (int, error) {
	return m.reader.Read(p)
}

func exactReaderErr(r io.Reader) error {
	ms, ok := r.(*multipartRelatedStream)
	if !ok || ms.exactReader == nil {
		return nil
	}
	return ms.exactReader.err
}

// exactSizeReader 按已知长度流式读取正文，不整段缓存在内存中，
// 同时感知上下文取消并在源流提前结束时返回 ErrInvalidRequest。
type exactSizeReader struct {
	ctx       context.Context
	r         io.Reader
	remaining int64
	err       error
}

func (e *exactSizeReader) Read(p []byte) (int, error) {
	if e.remaining <= 0 {
		return 0, io.EOF
	}
	if err := e.ctx.Err(); err != nil {
		e.err = err
		return 0, err
	}
	if int64(len(p)) > e.remaining {
		p = p[:e.remaining]
	}
	n, err := e.r.Read(p)
	e.remaining -= int64(n)
	if err != nil {
		if errors.Is(err, io.EOF) {
			if e.remaining > 0 {
				e.err = fmt.Errorf("%w: googledrive: source ended %d bytes before declared size", storage.ErrInvalidRequest, e.remaining)
				return n, e.err
			}
			return n, io.EOF
		}
		e.err = err
		return n, err
	}
	return n, nil
}

func newMultipartBoundary() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("googledrive: generate multipart boundary: %w", err)
	}
	return "lumichera_" + hex.EncodeToString(raw[:]), nil
}

func multipartRelatedBody(ctx context.Context, name, parentID string, update bool, r io.Reader, size int64) (io.Reader, string, int64, error) {
	if size < 0 {
		return nil, "", 0, fmt.Errorf("%w: googledrive: multipart upload requires known size", storage.ErrInvalidRequest)
	}
	metaObj := map[string]any{"name": name}
	if !update && parentID != "" {
		metaObj["parents"] = []string{parentID}
	}
	metaJSON, err := json.Marshal(metaObj)
	if err != nil {
		return nil, "", 0, fmt.Errorf("googledrive: encode multipart metadata: %w", err)
	}
	boundary, err := newMultipartBoundary()
	if err != nil {
		return nil, "", 0, err
	}
	prefix := fmt.Sprintf(
		"--%s\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n%s\r\n--%s\r\nContent-Type: application/octet-stream\r\n\r\n",
		boundary, string(metaJSON), boundary,
	)
	suffix := fmt.Sprintf("\r\n--%s--\r\n", boundary)
	exactR := &exactSizeReader{ctx: ctx, r: r, remaining: size}
	stream := &multipartRelatedStream{
		reader:      io.MultiReader(strings.NewReader(prefix), exactR, strings.NewReader(suffix)),
		exactReader: exactR,
	}
	totalLen := int64(len(prefix)) + size + int64(len(suffix))
	return stream, "multipart/related; boundary=" + boundary, totalLen, nil
}

func (d *Driver) sessionUpload(ctx context.Context, key string, r io.Reader, size int64) error {
	uploadURL, _, err := d.CreateFragmentSession(ctx, key)
	if err != nil {
		return err
	}
	fragment := d.fragmentSize()
	bufSize := fragment
	if size < bufSize {
		bufSize = size
	}
	release, err := d.AcquireUploadBuffer(ctx, bufSize)
	if err != nil {
		return err
	}
	defer release()

	buf := make([]byte, bufSize)
	src := &ctxReader{ctx: ctx, r: r}
	var offset int64
	completed := false
	for offset < size {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := int64(len(buf))
		if remain := size - offset; remain < want {
			want = remain
		}
		n, err := io.ReadFull(src, buf[:want])
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return fmt.Errorf("%w: googledrive: source ended early at %d/%d bytes", storage.ErrInvalidRequest, offset+int64(n), size)
			}
			return err
		}
		chunkEnd := offset + int64(n)
		chunkOffset := int64(0)
		for attempt := 0; attempt <= maxPartialAckRetries; attempt++ {
			res, putErr := d.putFragmentRangeDetailed(ctx, uploadURL, buf[chunkOffset:n], offset+chunkOffset, chunkEnd-1, size)
			if putErr != nil {
				return putErr
			}
			if res.done {
				if chunkEnd < size {
					return fmt.Errorf("googledrive: upload session finalized early at %d/%d bytes", chunkEnd, size)
				}
				completed = true
				offset = chunkEnd
				break
			}
			// 308 Resume Incomplete：必须核对远端确认偏移；尾段返回 308 绝不能视作成功。
			if res.hasNext && res.next >= chunkEnd {
				if chunkEnd == size {
					return errors.New("googledrive: upload session returned 308 on final fragment without completion")
				}
				offset = chunkEnd
				break
			}
			if res.hasNext && res.next > offset+chunkOffset && res.next < chunkEnd {
				if attempt == maxPartialAckRetries {
					return fmt.Errorf("googledrive: upload session partial confirmation exceeded retries at %d/%d bytes", res.next, size)
				}
				chunkOffset = res.next - offset
				continue
			}
			return fmt.Errorf("googledrive: upload session did not confirm fragment progress at %d/%d bytes", offset+chunkOffset, size)
		}
	}
	if !completed {
		return errors.New("googledrive: upload session ended without remote completion confirmation")
	}
	return nil
}

func (d *Driver) fragmentSize() int64 {
	fragment := d.cfg.FragmentSize
	if fragment <= 0 {
		fragment = defaultFragmentSize
	}
	if remainder := fragment % ValidFragmentMultiple; remainder != 0 {
		fragment -= remainder
	}
	if fragment <= 0 {
		fragment = defaultFragmentSize
	}
	return fragment
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	if err != nil {
		return n, err
	}
	if ctxErr := c.ctx.Err(); ctxErr != nil {
		return n, ctxErr
	}
	return n, nil
}

type stagedUpload struct {
	reader  io.Reader
	size    int64
	cleanup func()
}

func stageUnknown(ctx context.Context, r io.Reader) (stagedUpload, error) {
	if err := ctx.Err(); err != nil {
		return stagedUpload{}, err
	}
	target, err := storage.TempPath(storage.TempDir(), "googledrive-upload")
	if err != nil {
		return stagedUpload{}, err
	}
	file, err := os.Create(target)
	if err != nil {
		return stagedUpload{}, err
	}
	copyBuf := make([]byte, 32<<10)
	written, copyErr := io.CopyBuffer(file, &ctxReader{ctx: ctx, r: r}, copyBuf)
	if copyErr != nil {
		_ = file.Close()
		_ = os.Remove(target)
		return stagedUpload{}, copyErr
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(target)
		return stagedUpload{}, err
	}
	if err := ctx.Err(); err != nil {
		_ = os.Remove(target)
		return stagedUpload{}, err
	}
	reopened, err := os.Open(target)
	if err != nil {
		_ = os.Remove(target)
		return stagedUpload{}, err
	}
	var once sync.Once
	return stagedUpload{
		reader: reopened,
		size:   written,
		cleanup: func() {
			once.Do(func() {
				_ = reopened.Close()
				_ = os.Remove(target)
			})
		},
	}, nil
}

package googledrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"lumichera_storage_googledrive/internal/sdk/core/storage"
)

// FragmentPartSize 返回新建可恢复上传使用的分片大小。
//
// 不超过单次上传上限的文件返回 0，调用方整段重传。
func (d *Driver) FragmentPartSize(size int64) int64 {
	if size <= simpleUploadMaxSize {
		return 0
	}
	return d.fragmentSize()
}

// CreateFragmentSession 创建可恢复上传会话，返回会话地址。
func (d *Driver) CreateFragmentSession(ctx context.Context, key string) (string, int64, error) {
	parentID, name, existingID, err := d.prepareUpload(ctx, key)
	if err != nil {
		return "", 0, err
	}
	metadata := map[string]any{"name": name}
	endpoint := d.client.uploadBase + "/files?uploadType=resumable"
	method := http.MethodPost
	if existingID != "" {
		endpoint = d.client.uploadBase + "/files/" + existingID + "?uploadType=resumable"
		method = http.MethodPatch
	} else if parentID != "" {
		metadata["parents"] = []string{parentID}
	}
	payload, err := jsonMarshal(metadata)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", 0, fmt.Errorf("googledrive: build upload session: %w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Type", "application/octet-stream")
	if err := d.client.authorize(ctx, req); err != nil {
		return "", 0, err
	}
	resp, err := d.client.http.Do(req)
	if err != nil {
		return "", 0, wrapTransportError(ctx, "create upload session", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err := classifyStatus(&apiResponse{status: resp.StatusCode, header: resp.Header, body: body}); err != nil {
		return "", 0, err
	}
	location := strings.TrimSpace(resp.Header.Get("Location"))
	if location == "" {
		return "", 0, errors.New("googledrive: create upload session returned no Location header")
	}
	return location, 0, nil
}

// QueryFragmentOffset 查询可恢复上传已经收到的下一字节。
func (d *Driver) QueryFragmentOffset(ctx context.Context, uploadURL string) (int64, int64, error) {
	if strings.TrimSpace(uploadURL) == "" {
		return 0, 0, fmt.Errorf("%w: googledrive: upload url is empty", storage.ErrInvalidRequest)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, http.NoBody)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: googledrive: invalid upload url", storage.ErrInvalidRequest)
	}
	req.ContentLength = 0
	req.Header.Set("Content-Range", "bytes */*")
	if err := d.client.authorize(ctx, req); err != nil {
		return 0, 0, err
	}
	resp, err := d.client.http.Do(req)
	if err != nil {
		return 0, 0, wrapTransportError(ctx, "query upload session", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return 0, 0, fmt.Errorf("googledrive: query upload session: %w", storage.ErrUploadSessionGone)
	case http.StatusOK, http.StatusCreated:
		return 0, 0, fmt.Errorf("googledrive: upload session already completed: %w", storage.ErrUploadSessionGone)
	case 308:
		next, ok := nextFromRange(resp.Header.Get("Range"))
		if !ok {
			return 0, 0, nil
		}
		return next, 0, nil
	default:
		return 0, 0, classifyStatus(&apiResponse{status: resp.StatusCode, header: resp.Header, body: body})
	}
}

type fragmentResult struct {
	done    bool
	next    int64
	hasNext bool
}

func (d *Driver) putFragmentRangeDetailed(ctx context.Context, uploadURL string, data []byte, start, end, total int64) (fragmentResult, error) {
	if strings.TrimSpace(uploadURL) == "" {
		return fragmentResult{}, fmt.Errorf("%w: googledrive: upload url is empty", storage.ErrInvalidRequest)
	}
	if total <= 0 || start < 0 || end < start || end >= total {
		return fragmentResult{}, fmt.Errorf("%w: googledrive: invalid fragment range [%d,%d] total=%d", storage.ErrInvalidRequest, start, end, total)
	}
	if int64(len(data)) != end-start+1 {
		return fragmentResult{}, fmt.Errorf("%w: googledrive: fragment length %d does not match range [%d,%d]", storage.ErrInvalidRequest, len(data), start, end)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(data))
	if err != nil {
		return fragmentResult{}, fmt.Errorf("%w: googledrive: invalid upload url", storage.ErrInvalidRequest)
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	if err := d.client.authorize(ctx, req); err != nil {
		return fragmentResult{}, err
	}
	resp, err := d.client.http.Do(req)
	if err != nil {
		return fragmentResult{}, wrapTransportError(ctx, "upload fragment", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case 308:
		next, hasNext := nextFromRange(resp.Header.Get("Range"))
		return fragmentResult{done: false, next: next, hasNext: hasNext}, nil
	case http.StatusOK, http.StatusCreated:
		return fragmentResult{done: true, next: total, hasNext: true}, nil
	case http.StatusNotFound, http.StatusGone:
		return fragmentResult{}, fmt.Errorf("googledrive: upload fragment: %w", storage.ErrUploadSessionGone)
	default:
		return fragmentResult{}, classifyStatus(&apiResponse{status: resp.StatusCode, header: resp.Header, body: body})
	}
}

// PutFragmentRange 上传一段。308 表示尚未结束，200 或 201 表示对象已经生成。
// 仅当远端明确确认本段已完整接收（或对象已完成）时才返回 nil；
// 部分确认或尾段仍返回 308 时返回错误，促使调用方通过 QueryFragmentOffset 核对偏移并续传。
func (d *Driver) PutFragmentRange(ctx context.Context, uploadURL string, data []byte, start, end, total int64) (bool, int64, error) {
	res, err := d.putFragmentRangeDetailed(ctx, uploadURL, data, start, end, total)
	if err != nil {
		return false, 0, err
	}
	if res.done {
		return true, 0, nil
	}
	if end == total-1 {
		return false, 0, errors.New("googledrive: final fragment returned 308 without completion confirmation")
	}
	if !res.hasNext || res.next < end+1 {
		return false, 0, fmt.Errorf("googledrive: fragment range partially confirmed (next=%d, expected=%d)", res.next, end+1)
	}
	return false, 0, nil
}

// AbortFragmentSession 取消可恢复上传。会话已经不存在或返回 499 时视为幂等成功。
func (d *Driver) AbortFragmentSession(ctx context.Context, uploadURL string) error {
	if strings.TrimSpace(uploadURL) == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, uploadURL, nil)
	if err != nil {
		return fmt.Errorf("%w: googledrive: invalid upload url", storage.ErrInvalidRequest)
	}
	if d.client.tokens != nil {
		if err := d.client.authorize(ctx, req); err != nil {
			return err
		}
	}
	resp, err := d.client.http.Do(req)
	if err != nil {
		return wrapTransportError(ctx, "abort upload session", err)
	}
	defer resp.Body.Close()
	// Google Drive 取消可恢复上传成功时文档约定返回 499 Client Closed Request；
	// 404 / 410 / 2xx 均按幂等成功处理。
	if resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode == http.StatusGone ||
		resp.StatusCode == 499 ||
		resp.StatusCode == http.StatusNoContent ||
		(resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return classifyStatus(&apiResponse{status: resp.StatusCode, header: resp.Header, body: body})
}

func nextFromRange(header string) (int64, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, false
	}
	header = strings.TrimPrefix(header, "bytes=")
	startText, endText, ok := strings.Cut(header, "-")
	if !ok {
		return 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(startText), 10, 64)
	if err != nil || start != 0 {
		return 0, false
	}
	end, err := strconv.ParseInt(strings.TrimSpace(endText), 10, 64)
	if err != nil || end < 0 {
		return 0, false
	}
	return end + 1, true
}

func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

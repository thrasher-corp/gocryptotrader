package bybit

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"golang.org/x/net/http/httpguts"
)

// File upload limits
const (
	fileMD5Length     = 16
	maxFileUploadSize = 104857600
)

// emptyFileMD5 is the base64 encoding of the MD5 digest of an empty file
const emptyFileMD5 = "1B2M2Y8AsgTpgAmY7PhCfg=="

// File upload errors
var (
	errInvalidFileMD5        = errors.New("file MD5 must be the base64 encoding of a 16 byte MD5 digest")
	errFileLengthMD5Mismatch = errors.New("file length and MD5 disagree on whether the file is empty")
	errFileNameNotSet        = errors.New("file name not set")
	errFileMimeTypeNotSet    = errors.New("file MIME type not set")
	errInvalidFileMimeType   = errors.New("file MIME type must be valid UTF-8 and a valid header value with no space or tab at either end")
	errFileUploadSizeLimit   = errors.New("file is larger than the 100 MiB upload limit")
)

// GetFileUploadSign returns the resource ID and presigned URL for uploading a file, the first of three steps. The
// second PUTs the file to the URL within 30 minutes, outside Bybit's API, with the Content-Type header set to
// FileMimeType, Content-MD5 to FileMD5 and x-amz-acl to private; the third is ReportFileUpload (Get File Upload Sign)
func (e *Exchange) GetFileUploadSign(ctx context.Context, req *FileUploadSignRequest) (*FileUploadSignResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.FileType == "" {
		return nil, errFileTypeNotSet
	}
	// The upload's Content-MD5 header must be FileMD5 exactly, and the decoder skips line breaks, so only the canonical
	// encoding is accepted
	if digest, err := base64.StdEncoding.DecodeString(req.FileMD5); err != nil || len(digest) != fileMD5Length || base64.StdEncoding.EncodeToString(digest) != req.FileMD5 {
		return nil, fmt.Errorf("%w: %q", errInvalidFileMD5, req.FileMD5)
	}
	if req.FileLength > maxFileUploadSize {
		return nil, fmt.Errorf("%w: %d bytes", errFileUploadSizeLimit, req.FileLength)
	}
	if (req.FileLength == 0) != (req.FileMD5 == emptyFileMD5) {
		return nil, fmt.Errorf("%w: %d bytes with MD5 %q", errFileLengthMD5Mismatch, req.FileLength, req.FileMD5)
	}
	if req.FileName == "" {
		return nil, errFileNameNotSet
	}
	if req.FileMimeType == "" {
		return nil, errFileMimeTypeNotSet
	}
	// The upload's Content-Type header must be FileMimeType exactly, but HTTP/1.1 strips a header value's leading and
	// trailing spaces and tabs, HTTP/2 forbids them, and this request's JSON replaces invalid UTF-8
	if !httpguts.ValidHeaderFieldValue(req.FileMimeType) || strings.Trim(req.FileMimeType, " \t") != req.FileMimeType || !utf8.ValidString(req.FileMimeType) {
		return nil, fmt.Errorf("%w: %q", errInvalidFileMimeType, req.FileMimeType)
	}
	body := map[string]any{
		"fileType":     req.FileType,
		"fileMd5":      req.FileMD5,
		"fileLen":      req.FileLength,
		"fileName":     req.FileName,
		"fileMimeType": req.FileMimeType,
	}
	var resp *FileUploadSignResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/v5/file/get-file-upload-sign", nil, body, &resp, getFileUploadSignEPL)
}

// ReportFileUpload tells Bybit a file has been PUT to the URL GetFileUploadSign returned, which CommitComplianceAppeal
// needs before it accepts the file's resource ID (Report File Upload)
func (e *Exchange) ReportFileUpload(ctx context.Context, resourceID string) (*ReportFileUploadResponse, error) {
	if resourceID == "" {
		return nil, errResourceIDNotSet
	}
	var resp *ReportFileUploadResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/v5/file/report-file-upload", nil, map[string]any{"resourceId": resourceID}, &resp, reportFileUploadEPL)
}

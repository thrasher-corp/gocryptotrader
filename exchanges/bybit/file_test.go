package bybit

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

// fileTestResourceID is the upload of the fixtures, from Bybit's examples
const fileTestResourceID = "f1e8a33e-67cb-4683-803f-bb61238e435c"

func TestGetFileUploadSign(t *testing.T) {
	t.Parallel()
	// The file is Bybit's example: a 67 byte PNG whose MD5 digest, base64 encoded, is 2kKrf8GF2KJkDRtNGMDSXA==
	valid := FileUploadSignRequest{FileType: "fiat-image", FileMD5: "2kKrf8GF2KJkDRtNGMDSXA==", FileLength: 67, FileName: "test.png", FileMimeType: "image/png"}
	for _, tc := range []struct {
		name   string
		modify func(*FileUploadSignRequest)
		err    error
	}{
		{name: "no file type", modify: func(r *FileUploadSignRequest) { r.FileType = "" }, err: errFileTypeNotSet},
		{name: "no MD5", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "" }, err: errInvalidFileMD5},
		{name: "hexadecimal MD5", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "da42ab7fc185d8a2640d1b4d18c0d25c" }, err: errInvalidFileMD5},
		{name: "MD5 not base64", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "2kKrf8GF2KJkDRtNGMDSXA=" }, err: errInvalidFileMD5},
		{name: "MD5 with a line break", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "2kKrf8GF2KJk\nDRtNGMDSXA==" }, err: errInvalidFileMD5},
		{name: "MD5 ending in a carriage return and line feed", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "2kKrf8GF2KJkDRtNGMDSXA==\r\n" }, err: errInvalidFileMD5},
		{name: "MD5 with padding bits set", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "2kKrf8GF2KJkDRtNGMDSXB==" }, err: errInvalidFileMD5},
		{name: "MD5 in URL-safe base64", modify: func(r *FileUploadSignRequest) { r.FileMD5, r.FileLength = "kAFQmDzST7DWlj99KOF_cg==", 3 }, err: errInvalidFileMD5},
		{name: "MD5 of 17 bytes", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "2kKrf8GF2KJkDRtNGMDSXAA=" }, err: errInvalidFileMD5},
		{name: "MD5 of 18 bytes", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "2kKrf8GF2KJkDRtNGMDSXAAA" }, err: errInvalidFileMD5},
		{name: "file over the limit", modify: func(r *FileUploadSignRequest) { r.FileLength = 104857601 }, err: errFileUploadSizeLimit},
		{name: "empty file with another file's MD5", modify: func(r *FileUploadSignRequest) { r.FileLength = 0 }, err: errFileLengthMD5Mismatch},
		{name: "file with an empty file's MD5", modify: func(r *FileUploadSignRequest) { r.FileMD5 = "1B2M2Y8AsgTpgAmY7PhCfg==" }, err: errFileLengthMD5Mismatch},
		{name: "no file name", modify: func(r *FileUploadSignRequest) { r.FileName = "" }, err: errFileNameNotSet},
		{name: "no MIME type", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "" }, err: errFileMimeTypeNotSet},
		{name: "MIME type with a line break", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image/png\n" }, err: errInvalidFileMimeType},
		{name: "MIME type carrying another header", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image/png\r\nx-amz-acl: public-read" }, err: errInvalidFileMimeType},
		{name: "MIME type with a control character", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image/png\x00" }, err: errInvalidFileMimeType},
		{name: "MIME type with a delete character", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image\x7f/png" }, err: errInvalidFileMimeType},
		{name: "MIME type with a leading space", modify: func(r *FileUploadSignRequest) { r.FileMimeType = " image/png" }, err: errInvalidFileMimeType},
		{name: "MIME type with a leading tab", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "\timage/png" }, err: errInvalidFileMimeType},
		{name: "MIME type with a trailing space", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image/png " }, err: errInvalidFileMimeType},
		{name: "MIME type with a trailing tab", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image/png\t" }, err: errInvalidFileMimeType},
		{name: "MIME type with invalid UTF-8", modify: func(r *FileUploadSignRequest) { r.FileMimeType = "image/png; name=\"\xff\"" }, err: errInvalidFileMimeType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := valid
			tc.modify(&req)
			_, err := e.GetFileUploadSign(t.Context(), &req)
			assert.ErrorIs(t, err, tc.err, "GetFileUploadSign should return the expected error")
		})
	}

	t.Run("an upload is signed as given", func(t *testing.T) {
		t.Parallel()
		// Each MD5 is its file's: Bybit's example, an empty file, "abc", "hello world" and 104857600 zero bytes
		for _, tc := range []struct {
			name string
			req  FileUploadSignRequest
		}{
			{name: "Bybit's example", req: valid},
			{name: "empty file", req: FileUploadSignRequest{FileType: "fiat-pdf", FileMD5: "1B2M2Y8AsgTpgAmY7PhCfg==", FileName: "empty.pdf", FileMimeType: "application/pdf"}},
			{name: "MD5 with a slash", req: FileUploadSignRequest{FileType: "fiat-pdf", FileMD5: "kAFQmDzST7DWlj99KOF/cg==", FileLength: 3, FileName: "abc.pdf", FileMimeType: "application/pdf"}},
			{name: "MD5 with a plus", req: FileUploadSignRequest{FileType: "fiat-pdf", FileMD5: "XrY7u+Ae7tCTyyK7j1rNww==", FileLength: 11, FileName: "hello.pdf", FileMimeType: "application/pdf"}},
			{name: "file at the limit", req: FileUploadSignRequest{FileType: "fiat-video", FileMD5: "LygrhOfmCNWFJEntlAv8UQ==", FileLength: 104857600, FileName: "evidence.mp4", FileMimeType: "video/mp4"}},
			{name: "MIME type with a tab inside", req: FileUploadSignRequest{FileType: "fiat-image", FileMD5: "2kKrf8GF2KJkDRtNGMDSXA==", FileLength: 67, FileName: "test.png", FileMimeType: "image/png;\tcharset=binary"}},
			{name: "MIME type ending in a no-break space", req: FileUploadSignRequest{FileType: "fiat-image", FileMD5: "2kKrf8GF2KJkDRtNGMDSXA==", FileLength: 67, FileName: "test.png", FileMimeType: "image/png\u00a0"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := make(chan map[string]any, 1)
				ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "decoding the request should not error")
					select {
					case sent <- body:
					default:
						assert.Fail(t, "GetFileUploadSign should send the upload's details once")
					}
					_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"success","result":{"resourceId":"f1e8a33e-67cb-4683-803f-bb61238e435c","urlSign":"https://testnet-pay-security-xxx.s3.ap-southeast-1.amazonaws.com/user/appeal/2026-09-07f1e8a33e-67cb-4683-803f-bb61238e435c.png"},"retExtInfo":{},"time":1787053595200}`)
					assert.NoError(t, err, "writing the reply should not error")
				})
				req := tc.req
				result, err := ex.GetFileUploadSign(t.Context(), &req)
				require.NoError(t, err, "GetFileUploadSign must not error")
				assert.Equal(t, tc.req, req, "GetFileUploadSign should leave the caller's request as it was")
				assert.Equal(t, fileTestResourceID, result.ResourceID, "GetFileUploadSign should return the reply's resource ID")
				exp := map[string]any{"fileType": tc.req.FileType, "fileMd5": tc.req.FileMD5, "fileLen": float64(tc.req.FileLength), "fileName": tc.req.FileName, "fileMimeType": tc.req.FileMimeType}
				// The server takes the request before it replies
				select {
				case body := <-sent:
					assert.Equal(t, exp, body, "GetFileUploadSign should send the upload's details unchanged")
				default:
					assert.Fail(t, "GetFileUploadSign should send the upload's details")
				}
			})
		}
	})

	_, err := e.GetFileUploadSign(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFileUploadSign must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFileUploadSign(t.Context(), &valid)
	require.NoError(t, err, "GetFileUploadSign must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FileUploadSignResponse{
			ResourceID: fileTestResourceID,
			URLSign: "https://testnet-pay-security-xxx.s3.ap-southeast-1.amazonaws.com/user/appeal/2026-09-07f1e8a33e-67cb-4683-803f-bb61238e435c.png" +
				"?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=...&X-Amz-Date=20260907T082401Z&X-Amz-Expires=1800" +
				"&X-Amz-SignedHeaders=content-length%3Bcontent-md5%3Bcontent-type%3Bhost%3Bx-amz-acl&x-id=PutObject&X-Amz-Signature=...",
		}
		assert.Equal(t, exp, result, "GetFileUploadSign should decode every field")
		return
	}
	assert.NotEmpty(t, result.ResourceID, "GetFileUploadSign should return a resource ID")
}

func TestReportFileUpload(t *testing.T) {
	t.Parallel()
	_, err := e.ReportFileUpload(t.Context(), "")
	require.ErrorIs(t, err, errResourceIDNotSet, "ReportFileUpload must reject an empty resource ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	switch {
	case !mockTests:
		// The fixtures' upload is Bybit's example, expected not to be the account's, so Bybit should refuse the upload itself
		_, err := e.ReportFileUpload(t.Context(), fileTestResourceID)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "ReportFileUpload must return Bybit's refusal of the example upload")
		assert.NotErrorIs(t, err, request.ErrBadStatus, "Bybit should refuse the upload in its reply, not with an HTTP error status")
		assert.NotContains(t, genericRefusalCodes, apiErr.Code, "Bybit should refuse the upload rather than the request")
		return
	case e.HTTPRecording:
		t.Skip("a recording would save Bybit's refusal of the fixtures' upload over the reply replay reads")
	}
	result, err := e.ReportFileUpload(t.Context(), fileTestResourceID)
	require.NoError(t, err, "ReportFileUpload must not error")
	exp := &ReportFileUploadResponse{
		ShortTimeURL:        "https://fiat-ua-testnet.bycsi.com/user/appeal/2026-09-07f1e8a33e-67cb-4683-803f-bb61238e435c.png",
		Sign:                "exp=1788771243~hmac=a78b4bf589406d115a75a020f771870072023cbc30f651fe603d69711a437e22",
		EncryptedContentMD5: "LcTyh50nY2jm/tBnZWpKug==",
	}
	assert.Equal(t, exp, result, "ReportFileUpload should decode every field")
}

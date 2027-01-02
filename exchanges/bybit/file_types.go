package bybit

// FileUploadSignRequest describes a file to upload
type FileUploadSignRequest struct {
	// FileType is fiat-pdf, fiat-image or fiat-video
	FileType string
	// FileMD5 is the base64 encoding of the file's 16 byte MD5 digest, not of its hexadecimal form
	FileMD5 string
	// FileLength is the file's size in bytes, at most 100 MiB
	FileLength uint64
	// FileName is the full name, such as evidence.pdf
	FileName string
	// FileMimeType is the file's Content-Type: application/pdf for fiat-pdf, image/jpeg, image/png or image/jpg for
	// fiat-image, or a video type such as video/mp4 for fiat-video
	FileMimeType string
}

// FileUploadSignResponse holds where to upload a file and the resource ID that identifies it
type FileUploadSignResponse struct {
	// ResourceID identifies the file to ReportFileUpload and in ComplianceAppealResource
	ResourceID string `json:"resourceId"`
	// URLSign is the presigned S3 URL to PUT the file to, for 30 minutes
	URLSign string `json:"urlSign"`
}

// ReportFileUploadResponse holds a short-lived link to an uploaded file
type ReportFileUploadResponse struct {
	// ShortTimeURL previews or downloads the file with Sign appended as its query
	ShortTimeURL string `json:"shortTimeUrl"`
	// Sign holds the link's expiry, exp, and HMAC, hmac
	Sign string `json:"sign"`
	// EncryptedContentMD5 is Bybit's MD5 of the encrypted file, so it differs from FileUploadSignRequest.FileMD5
	EncryptedContentMD5 string `json:"encryptedContentMd5"`
}

package client

import (
	"context"
	"crypto/md5" //nolint:gosec // content addressing, not a security control; the hash algorithm is Starlink's choice
	"encoding/base64"
	"fmt"
	"strings"
)

// Local-content limits enforced by the API. Exceeding either produces an
// unhelpful terminal error from the service, so they are checked client-side
// where the message can name the actual problem.
const (
	// MaxLocalContentBytes is the 4MB ceiling on an uploaded portal page.
	MaxLocalContentBytes = 4 * 1024 * 1024
	// MaxLocalContentFilenameLength is the 100-character ceiling on the
	// uploaded filename.
	MaxLocalContentFilenameLength = 100
)

// LocalContent is an uploaded file the routers serve from their local HTTPS
// server: in practice, the captive portal page.
type LocalContent struct {
	FileContentID   string `json:"fileContentId"`
	FileContentHash string `json:"fileContentHash"`
}

// LocalContentHash computes the hash Starlink assigns to uploaded content:
// MD5, base64-encoded. Computing it locally is what makes an unchanged portal
// page a genuine no-op, because the hash can be compared against the live
// config BEFORE anything is uploaded. Without that check, every apply would
// mint a fresh content id and rewrite the config, churning the whole fleet to
// serve a byte-identical page.
func LocalContentHash(content []byte) string {
	sum := md5.Sum(content) //nolint:gosec // see the import comment
	return base64.StdEncoding.EncodeToString(sum[:])
}

// UploadLocalContent uploads content as a router-served file.
//
// The multipart field name must be exactly "File"; the API rejects any other
// field name with a generic error.
func (c *Client) UploadLocalContent(ctx context.Context, filename string, content []byte) (*LocalContent, error) {
	if err := ValidateLocalContent(filename, content); err != nil {
		return nil, err
	}

	body, contentType, err := multipartFile("File", filename, "text/html", content)
	if err != nil {
		return nil, terminalErr(0, "starlink: building local-content upload failed: %v", err)
	}

	var out LocalContent
	err = c.callJSON(ctx, request{
		method:      "POST",
		path:        "/public/v2/routers/local-content",
		rawBody:     body,
		contentType: contentType,
	}, &out)
	if err != nil {
		return nil, err
	}
	if out.FileContentID == "" || out.FileContentHash == "" {
		return nil, terminalErr(0, "starlink: local-content upload response was missing fileContentId/fileContentHash")
	}
	return &out, nil
}

// ValidateLocalContent enforces the documented upload limits.
func ValidateLocalContent(filename string, content []byte) error {
	if strings.TrimSpace(filename) == "" {
		return terminalErr(0, "starlink: local content filename must not be empty")
	}
	if len(filename) > MaxLocalContentFilenameLength {
		return terminalErr(0, "starlink: local content filename is %d characters; the maximum is %d",
			len(filename), MaxLocalContentFilenameLength)
	}
	if len(content) == 0 {
		return terminalErr(0, "starlink: local content must not be empty")
	}
	if len(content) > MaxLocalContentBytes {
		return terminalErr(0, "starlink: local content is %s; the maximum is %s",
			humanBytes(len(content)), humanBytes(MaxLocalContentBytes))
	}
	return nil
}

func humanBytes(n int) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := int64(n) / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}

package client

import (
	"context"
	"crypto/md5" //nolint:gosec // asserting the content-addressing hash, not securing anything
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
)

// The hash must match what Starlink computes server-side, because comparing
// it against the live config is what makes an unchanged page a real no-op.
func TestLocalContentHashIsMD5Base64(t *testing.T) {
	t.Parallel()

	content := []byte("<!doctype html><title>portal</title>")
	sum := md5.Sum(content) //nolint:gosec // see the import comment
	want := base64.StdEncoding.EncodeToString(sum[:])

	if got := LocalContentHash(content); got != want {
		t.Errorf("LocalContentHash = %q, want %q", got, want)
	}
}

func TestLocalContentHashIsStableAndContentAddressed(t *testing.T) {
	t.Parallel()

	a := LocalContentHash([]byte("same"))
	b := LocalContentHash([]byte("same"))
	c := LocalContentHash([]byte("different"))

	if a != b {
		t.Errorf("identical content hashed differently: %q vs %q", a, b)
	}
	if a == c {
		t.Error("different content produced the same hash")
	}
}

func TestValidateLocalContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		filename string
		content  []byte
		wantErr  string
	}{
		{"ok", "portal.html", []byte("<html></html>"), ""},
		{"empty filename", "", []byte("x"), "filename must not be empty"},
		{"filename too long", strings.Repeat("a", 101), []byte("x"), "maximum is 100"},
		{"filename at the limit", strings.Repeat("a", 100), []byte("x"), ""},
		{"empty content", "portal.html", nil, "must not be empty"},
		{"content too large", "portal.html", make([]byte, MaxLocalContentBytes+1), "maximum is 4.0 MB"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateLocalContent(tc.filename, tc.content)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// The multipart field name must be exactly "File"; anything else is rejected
// by the API with a generic, unhelpful error.
func TestUploadLocalContentUsesFileFieldName(t *testing.T) {
	t.Parallel()

	var gotField, gotFilename string
	var gotContent []byte

	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Errorf("parsing content type: %v", err)
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		part, err := mr.NextPart()
		if err != nil {
			t.Errorf("reading part: %v", err)
			return
		}
		gotField = part.FormName()
		gotFilename = part.FileName()
		gotContent, _ = io.ReadAll(part)

		writeJSON(t, w, http.StatusOK,
			`{"errors":[],"isValid":true,"content":{"fileContentId":"fc-1","fileContentHash":"hash-1"}}`)
	})

	content := []byte("<!doctype html><title>portal</title>")
	got, err := c.UploadLocalContent(context.Background(), "wow-portal-beta.html", content)
	if err != nil {
		t.Fatalf("UploadLocalContent: %v", err)
	}

	if gotField != "File" {
		t.Errorf("multipart field name = %q, want exactly %q", gotField, "File")
	}
	if gotFilename != "wow-portal-beta.html" {
		t.Errorf("filename = %q, want wow-portal-beta.html", gotFilename)
	}
	if string(gotContent) != string(content) {
		t.Errorf("uploaded content = %q, want %q", gotContent, content)
	}
	if got.FileContentID != "fc-1" || got.FileContentHash != "hash-1" {
		t.Errorf("got %+v, want fc-1/hash-1", got)
	}
}

func TestUploadLocalContentRequiresFileRefsInResponse(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{"fileContentId":"fc-1"}}`)
	})

	_, err := c.UploadLocalContent(context.Background(), "portal.html", []byte("x"))
	if err == nil {
		t.Fatal("expected an error when the upload response omits fileContentHash")
	}
	if !strings.Contains(err.Error(), "fileContentHash") {
		t.Errorf("error = %q, want it to name the missing field", err.Error())
	}
}

func TestUploadLocalContentValidatesBeforeUploading(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("oversized content reached the API; it must be rejected client-side")
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true}`)
	})

	_, err := c.UploadLocalContent(context.Background(), "portal.html", make([]byte, MaxLocalContentBytes+1))
	if err == nil {
		t.Fatal("expected a size validation error")
	}
	if ts.apiCalls.Load() != 0 {
		t.Errorf("api called %d times, want 0", ts.apiCalls.Load())
	}
}

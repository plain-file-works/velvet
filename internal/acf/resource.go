package acf

import (
	"errors"
	"io"
	"strings"
)

// MaxImageBytes bounds both clipboard imports and reads of persisted image resources.
const MaxImageBytes = 32 << 20

const resourcesPrefix = "resources/"
const conversationResources = resourcesPrefix + "conversation/"
const archiveResources = resourcesPrefix + "archive/"

// NewImage assigns an image ID and media type. The caller supplies
// its display name and optional pixel dimensions.
func NewImage(mime string, size int) Resource {
	r := Resource{ID: NewID(), Kind: "user_file", MIME: mime, Size: size}
	r.Source.Type = "file"
	return r
}

// imageExtensions fixes the ZIP naming rule independently of any user-facing
// filename or system MIME database.
var imageExtensions = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpeg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// memberName derives an image's ZIP path from the journal it belongs to. An
// empty name signals that the record cannot use the current naming rule.
func (r Resource) memberName() string {
	extension := imageExtensions[r.MIME]
	if r.Source.Type != "file" || extension == "" || r.ID == "" || strings.ContainsAny(r.ID, `/\`) {
		return ""
	}
	dir := conversationResources
	if r.archived {
		dir = archiveResources
	}
	return dir + r.ID + extension
}

// ReadImage reads the ZIP member and verifies its recorded length.
func (s *Archive) ReadImage(r Resource) ([]byte, error) {
	// The declared size must fit the image budget before decompressing the member.
	if r.Size <= 0 || r.Size > MaxImageBytes {
		return nil, errors.New("invalid image resource")
	}
	z, e := archive(s.file)
	if e != nil {
		return nil, e
	}
	name := r.memberName()
	if name == "" {
		return nil, errors.New("invalid image resource")
	}
	f, e := z.Open(name)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	// Read one extra byte to detect an undersized declaration without expanding the whole member.
	b, e := io.ReadAll(io.LimitReader(f, int64(r.Size)+1))
	if e != nil {
		return nil, e
	}
	if len(b) != r.Size {
		return nil, errors.New("image resource size mismatch")
	}
	return b, nil
}

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"

	"velvet/internal/acf"
	"velvet/internal/tui/i18n"
)

const maxImageBytes = acf.MaxImageBytes

// newImage validates clipboard image data and assigns the resource identity, media type,
// and dimensions.
func newImage(b []byte) (acf.Attachment, error) {
	if len(b) > maxImageBytes {
		return acf.Attachment{}, errors.New("image exceeds 32 MiB")
	}
	config, format, e := image.DecodeConfig(bytes.NewReader(b))
	if e != nil {
		return acf.Attachment{}, errors.New("clipboard does not contain a PNG or JPEG image")
	}
	r := acf.NewImage("image/"+format, len(b))
	r.Name = "clipboard-" + r.ID[:8] + "." + format
	r.Meta.Width = config.Width
	r.Meta.Height = config.Height
	return acf.Attachment{Info: r, Data: b}, nil
}

// commandImage reads image bytes from a clipboard helper with a size limit before building the
// attachment.
func commandImage(ctx context.Context, name string, args ...string) (acf.Attachment, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		return acf.Attachment{}, e
	}
	if e = cmd.Start(); e != nil {
		return acf.Attachment{}, e
	}
	b, e := io.ReadAll(io.LimitReader(pipe, maxImageBytes+1))
	pipe.Close()
	waitErr := cmd.Wait()
	if e != nil {
		return acf.Attachment{}, e
	}
	if len(b) > maxImageBytes {
		return acf.Attachment{}, errors.New("image exceeds 32 MiB")
	}
	if waitErr != nil {
		return acf.Attachment{}, waitErr
	}
	return newImage(b)
}

// clipboardImage reads an image into the draft. Linux readers share one deadline
// and try PNG before JPEG. A display can expose both Wayland and X11 clipboards.
func clipboardImage(lang i18n.Language) (acf.Attachment, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if runtime.GOOS == "darwin" {
		// AppKit converts the pasteboard bitmap to PNG without a temporary file.
		script := `ObjC.import('AppKit');ObjC.import('Foundation');const img=$.NSImage.alloc.initWithPasteboard($.NSPasteboard.generalPasteboard);const rep=$.NSBitmapImageRep.imageRepWithData(img.TIFFRepresentation);const png=rep.representationUsingTypeProperties($.NSBitmapImageFileTypePNG,$.NSDictionary.dictionary);$.NSFileHandle.fileHandleWithStandardOutput.writeData(png);`
		a, e := commandImage(ctx, "osascript", "-l", "JavaScript", "-e", script)
		if e != nil {
			return acf.Attachment{}, errors.New(lang.T("clipboard_read", e.Error()))
		}
		return a, nil
	}
	for _, mime := range []string{"image/png", "image/jpeg"} {
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			if a, e := commandImage(ctx, "wl-paste", "--no-newline", "--type", mime); e == nil {
				return a, nil
			}
		}
		if os.Getenv("DISPLAY") != "" {
			if a, e := commandImage(ctx, "xclip", "-selection", "clipboard", "-target", mime, "-out"); e == nil {
				return a, nil
			}
		}
	}
	// GNOME installations often include GTK but no xclip.
	script := `import gi,sys
gi.require_version("Gtk","3.0")
from gi.repository import Gtk,Gdk
p=Gtk.Clipboard.get(Gdk.SELECTION_CLIPBOARD).wait_for_image()
if p is None: sys.exit(1)
ok,b=p.save_to_bufferv("png",[],[])
if ok: sys.stdout.buffer.write(b)`
	if a, e := commandImage(ctx, "/usr/bin/python3", "-c", script); e == nil {
		return a, nil
	}
	return acf.Attachment{}, errors.New(lang.T("clipboard_empty"))
}

// userMessage commits the draft's image resources and the message referencing them in one archive
// replacement.
func (s *session) userMessage(text string, images []acf.Attachment) error {
	m := acf.NewRecord(acf.Message{Role: "user", Content: text}, "")
	for _, a := range images {
		m.Message.Images = append(m.Message.Images, a.Info.ID)
	}
	dir := s.workingDir()
	records := []acf.Record{m}
	// Only a new prompt marks the transition. Opening a copy or editing settings
	// must not change history or consume the notification.
	if old := s.file.LastWorkingDir(); old != "" && old != dir {
		note := fmt.Sprintf("[Environment] Working directory changed from %s to %s.", old, dir)
		records = []acf.Record{acf.NewRecord(acf.Message{Role: "user", Content: note}, ""), m}
	}
	return s.commitAt(records, images, dir)
}

package callmodal

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"path"
	"strings"
)

// File is one file part of a multipart upload (Knowledge.Upload, Voices.Clone, Batches.CSV, Compliance.DNCImport,
// ...). Reader is read once, when the request body is built.
type File struct {
	// Name is the file name sent to the API; the extension selects the knowledge base parser. When empty, the
	// operation's default is used (document.txt, sample.mp3, batch.csv or dnc.csv).
	Name string
	// Reader supplies the content.
	Reader io.Reader
	// ContentType is the part's media type; when empty it is guessed from the name's extension.
	ContentType string
}

// NewFile returns a File for content read from r.
func NewFile(name string, r io.Reader) File {
	return File{Name: name, Reader: r}
}

// FileFromString returns a File with the given text content.
func FileFromString(name, content string) File {
	return File{Name: name, Reader: strings.NewReader(content)}
}

type fileDefaults struct {
	name        string
	contentType string
}

var extensionTypes = map[string]string{
	".pdf":      "application/pdf",
	".txt":      "text/plain",
	".md":       "text/markdown",
	".markdown": "text/markdown",
	".docx":     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".html":     "text/html",
	".htm":      "text/html",
	".csv":      "text/csv",
	".json":     "application/json",
	".mp3":      "audio/mpeg",
	".wav":      "audio/wav",
	".m4a":      "audio/mp4",
	".ogg":      "audio/ogg",
	".flac":     "audio/flac",
	".webm":     "audio/webm",
}

// guessContentType maps a file name's extension to a media type (application/octet-stream when unknown).
func guessContentType(name string) string {
	if t, ok := extensionTypes[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	return "application/octet-stream"
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")

func (f File) write(w *multipart.Writer, field string, d fileDefaults) error {
	if f.Reader == nil {
		return fmt.Errorf("file field %q has no Reader", field)
	}
	name := f.Name
	if name == "" {
		name = d.name
	}
	contentType := f.ContentType
	if contentType == "" {
		if f.Name == "" && d.contentType != "" {
			contentType = d.contentType
		} else if d.contentType != "" && guessContentType(name) == "application/octet-stream" {
			contentType = d.contentType
		} else {
			contentType = guessContentType(name)
		}
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoteEscaper.Replace(field), quoteEscaper.Replace(name)))
	h.Set("Content-Type", contentType)
	part, err := w.CreatePart(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, f.Reader)
	return err
}

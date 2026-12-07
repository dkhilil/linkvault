package archives

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
)

// uploadedFile is a file of a form, as formidable described it.
type uploadedFile struct {
	// Mimetype is the part's Content-Type header as sent.
	Mimetype string
	Data     []byte
}

// form is what formidable parsed: text fields and files by name.
type form struct {
	fields map[string][]string
	files  map[string][]uploadedFile
}

// field is the first value of a text field.
func (f *form) field(name string) (string, bool) {
	if v := f.fields[name]; len(v) > 0 {
		return v[0], true
	}
	return "", false
}

// file is files[name][0].
func (f *form) file(name string) *uploadedFile {
	if v := f.files[name]; len(v) > 0 {
		return &v[0]
	}
	return nil
}

var errForm = errors.New("invalid form")

const maxFieldsBytes = 20 * 1024 * 1024 // formidable's maxFieldsSize

var (
	multipartType = regexp.MustCompile(`(?i)multipart`)
	octetStream   = regexp.MustCompile(`(?i)octet-stream`)
	boundaryParam = regexp.MustCompile(`(?i)boundary=(?:"([^"]+)"|([^;]+))`)
	partName      = regexp.MustCompile(`(?i)\bname=("([^"]*)"|([^\(\)<>@,;:\\"\/\[\]\?=\{\}\s\t/]+))`)
)

// parseForm reads the body as formidable({maxFields: 1, maxFiles: 1,
// maxFileSize}) did for the upload routes: a multipart body, where a part
// with a Content-Type is a file (whatever its name) and one without is a
// field; or a raw application/octet-stream body, which is one file named
// "file". Every way formidable failed (no or unknown Content-Type, a bad
// body, more than one field or file, an empty file, one over maxFileSize)
// is errForm. Other bodies (JSON, urlencoded) have no files.
func parseForm(r *http.Request, maxFileSize float64) (*form, error) {
	f := &form{fields: map[string][]string{}, files: map[string][]uploadedFile{}}
	contentType := strings.Join(r.Header.Values("Content-Type"), ", ")
	switch {
	case r.ContentLength == 0:
		// formidable expected no bytes and parsed nothing.
		return f, nil
	case contentType == "":
		return nil, errForm
	case multipartType.MatchString(contentType):
		return f, f.readMultipart(r.Body, contentType, maxFileSize)
	case octetStream.MatchString(contentType):
		// Its type is never one an upload accepts, so the body isn't read.
		f.files["file"] = []uploadedFile{{Mimetype: contentType}}
		return f, nil
	case strings.Contains(strings.ToLower(contentType), "urlencoded"), strings.Contains(strings.ToLower(contentType), "json"):
		// Fields only; whether they parse doesn't change the answer, as
		// there is no file.
		return f, nil
	}
	return nil, errForm
}

func (f *form) readMultipart(body io.Reader, contentType string, maxFileSize float64) error {
	m := boundaryParam.FindStringSubmatch(contentType)
	if m == nil {
		return errForm
	}
	boundary := m[1]
	if boundary == "" {
		boundary = m[2]
	}

	reader := multipart.NewReader(body, boundary)
	var fieldCount, fileCount int
	var fieldsBytes, filesBytes float64
	for {
		// Raw: formidable decoded no quoted-printable.
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errForm
		}

		var data io.Reader = part
		switch encoding := strings.ToLower(part.Header.Get("Content-Transfer-Encoding")); encoding {
		case "", "binary", "7bit", "8bit", "utf-8":
		case "base64":
			data = base64.NewDecoder(base64.StdEncoding, &skipNewlines{part})
		default:
			return errForm
		}

		name := ""
		if m := partName.FindStringSubmatch(part.Header.Get("Content-Disposition")); m != nil {
			name = m[2] + m[3]
		}
		mimetype := part.Header.Get("Content-Type")

		if mimetype == "" {
			value, err := io.ReadAll(io.LimitReader(data, int64(maxFieldsBytes-fieldsBytes)+1))
			if err != nil {
				return errForm
			}
			if fieldsBytes += float64(len(value)); fieldsBytes > maxFieldsBytes {
				return errForm
			}
			if fieldCount++; fieldCount > 1 {
				return errForm
			}
			// StringDecoder put U+FFFD for bytes that aren't UTF-8.
			f.fields[name] = append(f.fields[name], strings.ToValidUTF8(string(value), "\uFFFD"))
			continue
		}

		if fileCount++; fileCount > 1 {
			return errForm
		}
		var buf bytes.Buffer
		if err := copyLimited(&buf, data, maxFileSize-filesBytes); err != nil {
			return err
		}
		filesBytes += float64(buf.Len())
		if buf.Len() == 0 || float64(buf.Len()) > maxFileSize {
			return errForm
		}
		f.files[name] = append(f.files[name], uploadedFile{Mimetype: mimetype, Data: buf.Bytes()})
	}
}

// copyLimited copies src to dst, failing once more than limit bytes came;
// a NaN limit (from a NEXT_PUBLIC_MAX_FILE_BUFFER that isn't a number)
// never fails, as formidable's comparisons with NaN didn't.
func copyLimited(dst *bytes.Buffer, src io.Reader, limit float64) error {
	if limit != limit {
		_, err := dst.ReadFrom(src)
		return wrapForm(err)
	}
	if limit < 0 {
		limit = 0
	}
	n, err := dst.ReadFrom(io.LimitReader(src, int64(limit)+1))
	if err != nil {
		return wrapForm(err)
	}
	if float64(n) > limit {
		return errForm
	}
	return nil
}

func wrapForm(err error) error {
	if err != nil {
		return fmt.Errorf("%w: %w", errForm, err)
	}
	return nil
}

// skipNewlines drops the line breaks of a base64 body.
type skipNewlines struct{ r io.Reader }

func (s *skipNewlines) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	kept := 0
	for _, c := range p[:n] {
		if c != '\r' && c != '\n' {
			p[kept] = c
			kept++
		}
	}
	return kept, err
}

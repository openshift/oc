package inspect

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/cli-runtime/pkg/printers"
)

// windowsIllegalFileNameChars are rejected by Windows in a file or directory name.
// Kubernetes path-segment names may contain them; ':' is common in RBAC names
// such as system:controller:ttl-controller.
const windowsIllegalFileNameChars = `<>:"/\|?*`

type fileWriterSource interface {
	Stream(context.Context) (io.ReadCloser, error)
}

type TextWriterSource struct {
	Text string
}

func (t *TextWriterSource) Stream(ctx context.Context) (io.ReadCloser, error) {
	return &resourceWriterReadCloser{buffer: bytes.NewBuffer([]byte(t.Text))}, nil
}

type resourceWriterSource struct {
	obj     runtime.Object
	printer printers.ResourcePrinter
}

func (r *resourceWriterSource) Stream(ctx context.Context) (io.ReadCloser, error) {
	buf := bytes.NewBuffer(nil)
	if err := r.printer.PrintObj(r.obj, buf); err != nil {
		return nil, err
	}

	return &resourceWriterReadCloser{buffer: buf}, nil
}

type resourceWriterReadCloser struct {
	buffer *bytes.Buffer
}

func (r *resourceWriterReadCloser) Read(p []byte) (n int, err error) {
	return r.buffer.Read(p)
}

func (r *resourceWriterReadCloser) Close() error {
	return nil
}

type simpleFileWriter struct{}

func (f *simpleFileWriter) Write(ctx context.Context, filepath string, src fileWriterSource) error {
	filepath = sanitizeFilePath(filepath)
	dest, err := os.OpenFile(filepath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	defer dest.Close()

	readCloser, err := src.Stream(ctx)
	if err != nil {
		return err
	}
	defer readCloser.Close()

	_, err = io.Copy(dest, readCloser)
	return err
}

type MultiSourceFileWriter struct {
	printer printers.ResourcePrinter
}

func (f *MultiSourceFileWriter) WriteFromSource(ctx context.Context, filepath string, source fileWriterSource) error {
	writer := &simpleFileWriter{}
	return writer.Write(ctx, filepath, source)
}

func (f *MultiSourceFileWriter) WriteFromResource(ctx context.Context, filepath string, obj runtime.Object) error {
	source := &resourceWriterSource{
		obj:     obj,
		printer: f.printer,
	}

	writer := &simpleFileWriter{}
	return writer.Write(ctx, filepath, source)
}

func NewMultiSourceWriter(printer printers.ResourcePrinter) *MultiSourceFileWriter {
	return &MultiSourceFileWriter{printer: printer}
}

// sanitizeFilePath returns filePath with a basename Windows can create.
// Directory components are left unchanged, including a Windows drive prefix.
func sanitizeFilePath(filePath string) string {
	i := strings.LastIndexAny(filePath, `/\`)
	if i < 0 {
		return sanitizeFileName(filePath)
	}
	return filePath[:i+1] + sanitizeFileName(filePath[i+1:])
}

// sanitizeFileName replaces characters that are illegal in Windows file names.
// The object YAML still contains the original metadata.name.
func sanitizeFileName(name string) string {
	sanitized := strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(windowsIllegalFileNameChars, r) {
			return '_'
		}
		return r
	}, name)
	sanitized = strings.TrimRight(sanitized, " .")
	if sanitized == "" {
		return "_"
	}
	return sanitized
}

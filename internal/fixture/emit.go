package fixture

import (
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
)

// Emit は、入れ物を最初から最後まで w に書き出す（実際のファイルを作るとき用）。
// 形式は tar・zip（無圧縮）・targz（tar を gzip にした物）・zipdeflate（圧縮した zip）。
// 圧縮した形は位置から作れないので、Range で返す道具ではなく、この書き出しで作る。
func Emit(w io.Writer, s Spec, level int) error {
	switch s.Format {
	case "tar", "zip":
		img, err := New(s)
		if err != nil {
			return err
		}
		_, err = io.CopyBuffer(w, io.NewSectionReader(img, 0, img.Size()), make([]byte, 1<<20))
		return err
	case "targz":
		s.Format = "tar"
		img, err := New(s)
		if err != nil {
			return err
		}
		gw, err := gzip.NewWriterLevel(w, level)
		if err != nil {
			return err
		}
		if _, err := io.CopyBuffer(gw, io.NewSectionReader(img, 0, img.Size()), make([]byte, 1<<20)); err != nil {
			return err
		}
		return gw.Close()
	case "zipdeflate":
		return emitZipDeflate(w, s, level)
	}
	return errors.New("format must be tar, zip, targz or zipdeflate")
}

type contentReader struct {
	c      *Content
	size   int64
	markAt int64
	off    int64
}

func (r *contentReader) Read(p []byte) (int, error) {
	if r.off >= r.size {
		return 0, io.EOF
	}
	if rest := r.size - r.off; int64(len(p)) > rest {
		p = p[:rest]
	}
	r.c.Fill(p, r.off, r.markAt)
	r.off += int64(len(p))
	return len(p), nil
}

func emitZipDeflate(w io.Writer, s Spec, level int) error {
	if s.Members <= 0 || s.MemberSize < 0 {
		return errors.New("members must be positive and member size must not be negative")
	}
	c, err := NewContent(s.Fill, s.Marker)
	if err != nil {
		return err
	}
	if s.MarkerMember >= s.Members {
		return errors.New("marker member is out of range")
	}
	if s.MarkerMember >= 0 && (s.MarkerAt < 0 || s.MarkerAt+int64(len(c.Marker())) > s.MemberSize) {
		return errors.New("marker does not fit in the member")
	}
	zw := zip.NewWriter(w)
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, level)
	})
	buf := make([]byte, 1<<20)
	for i := int64(0); i < s.Members; i++ {
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("f%09d.bin", i), Method: zip.Deflate})
		if err != nil {
			return err
		}
		if _, err := io.CopyBuffer(fw, &contentReader{c: c, size: s.MemberSize, markAt: s.markAt(i)}, buf); err != nil {
			return err
		}
	}
	return zw.Close()
}

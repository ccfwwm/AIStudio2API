package api

import (
	"fmt"
	"io"
	"os"
)

type mediaDownloadTemp struct{ *os.File }

func (f *mediaDownloadTemp) CloseAndRemove() { name := f.Name(); _ = f.Close(); _ = os.Remove(name) }
func newMediaDownloadTemp(r io.Reader, size int64) (*mediaDownloadTemp, error) {
	f, err := os.CreateTemp("", "aistudio-media-download-*")
	if err != nil {
		return nil, err
	}
	out := &mediaDownloadTemp{f}
	n, err := io.Copy(f, io.LimitReader(r, size+1))
	if err == nil && n != size {
		err = fmt.Errorf("media length mismatch")
	}
	if err != nil {
		out.CloseAndRemove()
		return nil, err
	}
	_, err = f.Seek(0, io.SeekStart)
	if err != nil {
		out.CloseAndRemove()
		return nil, err
	}
	return out, nil
}
func mediaExtension(mime string) string {
	switch mime {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "audio/wav":
		return ".wav"
	case "audio/mpeg":
		return ".mp3"
	default:
		return ".png"
	}
}

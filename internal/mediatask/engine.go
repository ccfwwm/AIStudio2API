package mediatask

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"
	"sync"
	"time"
)

type ObjectStore interface {
	Put(context.Context, string, string, []byte) error
	Verify(context.Context, string, string, int64) error
	Get(context.Context, string, string) (io.ReadCloser, int64, error)
	Delete(context.Context, string) error
	URL(string) string
}
type Generated struct {
	Data   []byte
	MIME   string
	Result json.RawMessage
}
type Execute func(context.Context, Task, []byte) (Generated, error)

var ErrUncertain = errors.New("upstream generation outcome is uncertain")

type Engine struct {
	*Store
	objects              ObjectStore
	execute              Execute
	retention, timeLimit time.Duration
	cancel               context.CancelFunc
	wg                   sync.WaitGroup
}
type manifest struct {
	MIME   string
	Size   int64
	SHA    string
	Result json.RawMessage
}

func New(parent context.Context, store *Store, objects ObjectStore, execute Execute, workers int, retention, timeout time.Duration) (*Engine, error) {
	if workers < 1 || workers > 32 || retention <= 0 || timeout <= 0 {
		return nil, fmt.Errorf("invalid media worker, retention or timeout setting")
	}
	e := &Engine{Store: store, objects: objects, execute: execute, retention: retention, timeLimit: timeout}
	// A generation is never retried after a crash unless its output was committed to disk.
	rows, err := store.db.Query("SELECT " + columns + " FROM media_tasks WHERE status='in_progress'")
	if err != nil {
		return nil, err
	}
	var interrupted []Task
	for rows.Next() {
		t, readErr := scan(rows)
		if readErr != nil {
			rows.Close()
			return nil, readErr
		}
		interrupted = append(interrupted, t)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, t := range interrupted {
		if _, err := e.readManifest(t); err == nil {
			_, err = store.db.Exec("UPDATE media_tasks SET stage='upload_pending' WHERE id=?", t.ID)
			if err != nil {
				return nil, err
			}
		} else if err = e.fail(t, "unknown", "generation_interrupted", "Generation was interrupted; reconcile before creating another task"); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(parent)
	e.cancel = cancel
	for range workers {
		e.wg.Add(1)
		go e.worker(ctx)
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.clean(ctx)
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.clean(ctx)
			}
		}
	}()
	return e, nil
}
func (e *Engine) Close() error { e.cancel(); e.wg.Wait(); return e.Store.Close() }
func (e *Engine) Decorate(t Task) Task {
	if t.Status == "completed" {
		t.URL = e.objects.URL(t.Key)
		t.Output = []Artifact{{t.URL, t.MIME, t.Size, t.SHA}}
	}
	return t
}
func (e *Engine) worker(ctx context.Context) {
	defer e.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		t, err := e.claim(ctx)
		if err == nil {
			e.process(ctx, t)
			continue
		}
		if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			slog.Error("media queue read failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (e *Engine) readManifest(t Task) (manifest, error) {
	var m manifest
	b, err := os.ReadFile(e.path(t.ID, ".manifest"))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		return m, err
	}
	f, err := os.Open(e.path(t.ID, ".output"))
	if err != nil {
		return m, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err == nil && (n != m.Size || hex.EncodeToString(h.Sum(nil)) != m.SHA) {
		err = fmt.Errorf("spooled media checksum mismatch")
	}
	return m, err
}
func (e *Engine) process(parent context.Context, t Task) {
	ctx, cancel := context.WithTimeout(parent, e.timeLimit)
	defer cancel()
	if t.Stage == "generating" {
		payload, err := os.ReadFile(e.path(t.ID, ".request"))
		if err != nil {
			e.recordFailure(t, "failed", "input_unavailable", err)
			return
		}
		out, err := e.execute(ctx, t, payload)
		if err != nil {
			status := "failed"
			code := "generation_failed"
			if ctx.Err() != nil || errors.Is(err, ErrUncertain) {
				status = "unknown"
				code = "generation_interrupted"
			}
			e.recordFailure(t, status, code, err)
			return
		}
		if len(out.Data) == 0 || !strings.HasPrefix(out.MIME, t.Kind+"/") {
			e.recordFailure(t, "failed", "missing_media", errors.New("model returned no matching media"))
			return
		}
		h := sha256.Sum256(out.Data)
		m := manifest{out.MIME, int64(len(out.Data)), hex.EncodeToString(h[:]), out.Result}
		b, _ := json.Marshal(m)
		if err = atomicWrite(e.path(t.ID, ".output"), out.Data); err == nil {
			err = atomicWrite(e.path(t.ID, ".manifest"), b)
		}
		if err != nil {
			e.recordFailure(t, "unknown", "output_checkpoint_failed", err)
			return
		}
		if _, err = e.db.Exec("UPDATE media_tasks SET stage='uploading' WHERE id=?", t.ID); err != nil {
			slog.Error("media checkpoint database failed", "task", t.ID)
			return
		}
	}
	m, err := e.readManifest(t)
	if err != nil {
		e.recordFailure(t, "unknown", "output_unavailable", err)
		return
	}
	data, err := os.ReadFile(e.path(t.ID, ".output"))
	if err != nil {
		e.recordFailure(t, "unknown", "output_unavailable", err)
		return
	}
	ext := ".png"
	switch m.MIME {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	case "video/mp4":
		ext = ".mp4"
	case "video/webm":
		ext = ".webm"
	case "audio/wav":
		ext = ".wav"
	case "audio/mpeg":
		ext = ".mp3"
	}
	key := path.Join("aistudio2api", t.Kind+"s", time.Unix(t.CreatedAt, 0).UTC().Format("2006/01/02"), t.ID+ext)
	err = e.objects.Put(ctx, key, m.MIME, data)
	if err == nil {
		err = e.objects.Verify(ctx, key, m.MIME, m.Size)
	}
	if err != nil {
		// No generation retry: the committed output remains the upload source.
		_, dbErr := e.db.Exec("UPDATE media_tasks SET stage='upload_pending',error_code='upload_failed',error_message='Object upload or CDN verification failed; retrying stored output',next_attempt=?,attempts=attempts+1 WHERE id=?", time.Now().Add(time.Minute).Unix(), t.ID)
		if dbErr != nil {
			slog.Error("media upload retry persistence failed", "task", t.ID)
		}
		return
	}
	now := time.Now()
	_, err = e.db.Exec(`UPDATE media_tasks SET status='completed',stage='completed',completed=?,expires=?,object_key=?,mime=?,bytes=?,sha=?,result=?,error_code='',error_message='' WHERE id=?`, now.Unix(), now.Add(e.retention).Unix(), key, m.MIME, m.Size, m.SHA, []byte(m.Result), t.ID)
	if err != nil {
		slog.Error("media completion persistence failed", "task", t.ID)
		return
	}
	for _, suffix := range []string{".request", ".output", ".manifest"} {
		_ = os.Remove(e.path(t.ID, suffix))
	}
}
func (e *Engine) recordFailure(t Task, status, code string, err error) {
	// Upstream errors may contain account details. Public diagnostics are deliberately bounded.
	message := "Media generation failed; inspect the task diagnostics"
	if status == "unknown" {
		message = "Generation state is uncertain; reconcile before resubmitting"
	}
	if persistErr := e.fail(t, status, code, message); persistErr != nil {
		slog.Error("media failure persistence failed", "task", t.ID)
	}
	slog.Warn("media task stopped", "task", t.ID, "code", code, "error_type", fmt.Sprintf("%T", err))
}
func (e *Engine) clean(ctx context.Context) {
	rows, err := e.db.QueryContext(ctx, "SELECT "+columns+" FROM media_tasks WHERE expires>0 AND expires<=? AND object_key<>''", time.Now().Unix())
	if err != nil {
		return
	}
	var expired []Task
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			break
		}
		expired = append(expired, t)
	}
	rows.Close()
	for _, t := range expired {
		if ctx.Err() != nil {
			return
		}
		if !strings.HasPrefix(t.Key, "aistudio2api/"+t.Kind+"s/"+time.Unix(t.CreatedAt, 0).UTC().Format("2006/01/02")+"/"+t.ID+".") {
			continue
		}
		if err := e.objects.Delete(ctx, t.Key); err != nil {
			continue
		}
		_, _ = e.db.Exec("UPDATE media_tasks SET status='expired',stage='expired',object_key='',result=NULL WHERE id=?", t.ID)
		for _, suffix := range []string{".request", ".output", ".manifest"} {
			_ = os.Remove(e.path(t.ID, suffix))
		}
	}
}

// Content reads from the authenticated object endpoint, never a user-provided URL.
func (e *Engine) Content(ctx context.Context, t Task, byteRange string) (io.ReadCloser, int64, error) {
	return e.objects.Get(ctx, t.Key, byteRange)
}

func (e *Engine) Delete(ctx context.Context, owner, id string) error {
	t, err := e.Get(ctx, owner, id)
	if err != nil {
		return err
	}
	if t.Status == "queued" || t.Status == "in_progress" {
		return ErrNotReady
	}
	if t.Key != "" {
		if !strings.HasPrefix(t.Key, "aistudio2api/"+t.Kind+"s/") {
			return ErrConflict
		}
		if err = e.objects.Delete(ctx, t.Key); err != nil {
			return err
		}
	}
	_, err = e.db.ExecContext(ctx, "UPDATE media_tasks SET status='expired',stage='expired',expires=?,object_key='',result=NULL WHERE id=?", time.Now().Unix(), id)
	if err == nil {
		for _, suffix := range []string{".request", ".output", ".manifest"} {
			_ = os.Remove(e.path(id, suffix))
		}
	}
	return err
}

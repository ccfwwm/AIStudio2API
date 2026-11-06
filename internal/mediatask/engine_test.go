package mediatask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeObjects struct {
	mu       sync.Mutex
	data     map[string][]byte
	puts     int
	failures int
	deleted  []string
}

func (f *fakeObjects) Put(_ context.Context, key, _ string, b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	if f.failures > 0 {
		f.failures--
		return errors.New("upload outage")
	}
	f.data[key] = bytes.Clone(b)
	return nil
}
func (f *fakeObjects) Verify(_ context.Context, key, _ string, n int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if int64(len(f.data[key])) != n {
		return errors.New("missing object")
	}
	return nil
}
func (f *fakeObjects) Get(_ context.Context, key, _ string) (io.ReadCloser, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := bytes.Clone(f.data[key])
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}
func (f *fakeObjects) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, key)
	delete(f.data, key)
	return nil
}
func (f *fakeObjects) URL(key string) string { return "https://cdn.example/" + key }
func openTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		if strings.Contains(err.Error(), "requires cgo") {
			t.Skip("SQLite CGO tests run in the Linux checks image")
		}
		t.Fatal(err)
	}
	return s
}
func waitTask(t *testing.T, s *Store, id, status, stage string) Task {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		task, err := s.Get(context.Background(), "owner", id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == status && (stage == "" || task.Stage == stage) {
			return task
		}
		time.Sleep(10 * time.Millisecond)
	}
	task, _ := s.Get(context.Background(), "owner", id)
	t.Fatalf("task did not reach %s/%s: %+v", status, stage, task)
	return Task{}
}

func TestIdempotencyConcurrencyAndOwnership(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	defer s.Close()
	var wg sync.WaitGroup
	ids := make(chan string, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task, err := s.Submit(context.Background(), "owner", "same", "image", "model", []byte(`{"prompt":"a"}`))
			if err != nil {
				t.Error(err)
				return
			}
			ids <- task.ID
		}()
	}
	wg.Wait()
	close(ids)
	id := ""
	for value := range ids {
		if id == "" {
			id = value
		}
		if value != id {
			t.Fatal("duplicate task IDs")
		}
	}
	if _, err := s.Submit(context.Background(), "owner", "same", "image", "model", []byte(`{"prompt":"b"}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict=%v", err)
	}
	if _, err := s.Get(context.Background(), "other", id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("owner leak=%v", err)
	}
	if _, err := s.ByIdempotency(context.Background(), "other", "same"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recovery owner leak=%v", err)
	}
}

func TestUploadRetryDoesNotRegenerate(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	objects := &fakeObjects{data: map[string][]byte{}, failures: 1}
	var calls atomic.Int32
	task, err := s.Submit(context.Background(), "owner", "retry", "video", "model", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(context.Background(), s, objects, func(context.Context, Task, []byte) (Generated, error) {
		calls.Add(1)
		return Generated{Data: []byte("video bytes"), MIME: "video/mp4", Result: json.RawMessage(`{"format":"url"}`)}, nil
	}, 1, 15*24*time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	waitTask(t, s, task.ID, "in_progress", "upload_pending")
	if _, err = s.db.Exec("UPDATE media_tasks SET next_attempt=0 WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	done := waitTask(t, s, task.ID, "completed", "")
	if calls.Load() != 1 {
		t.Fatalf("generated %d times", calls.Load())
	}
	if done.ExpiresAt-done.CompletedAt != 15*24*60*60 {
		t.Fatal("wrong retention")
	}
	decorated := e.Decorate(done)
	if decorated.URL == "" || len(decorated.Output) != 1 {
		t.Fatal("missing URL")
	}
	if _, err = s.Get(context.Background(), "owner", task.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRestartNeverReplaysUncertainGeneration(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	unknown, _ := s.Submit(context.Background(), "owner", "unknown", "image", "model", []byte(`{}`))
	claimed, err := s.claim(context.Background())
	if err != nil || claimed.ID != unknown.ID {
		t.Fatal(err)
	}
	stored, _ := s.Submit(context.Background(), "owner", "stored", "image", "model", []byte(`{}`))
	_, err = s.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("finished image")
	h := sha256.Sum256(data)
	meta := manifest{MIME: "image/png", Size: int64(len(data)), SHA: hex.EncodeToString(h[:]), Result: json.RawMessage(`{"format":"url"}`)}
	b, _ := json.Marshal(meta)
	if err = atomicWrite(s.path(stored.ID, ".output"), data); err != nil {
		t.Fatal(err)
	}
	if err = atomicWrite(s.path(stored.ID, ".manifest"), b); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = openTestStore(t, dir)
	var calls atomic.Int32
	objects := &fakeObjects{data: map[string][]byte{}}
	e, err := New(context.Background(), s, objects, func(context.Context, Task, []byte) (Generated, error) {
		calls.Add(1)
		return Generated{}, errors.New("must not generate")
	}, 1, time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	waitTask(t, s, unknown.ID, "unknown", "")
	waitTask(t, s, stored.ID, "completed", "")
	if calls.Load() != 0 {
		t.Fatal("restarted generation")
	}
}

func TestExpiryOnlyDeletesRegisteredObjects(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	objects := &fakeObjects{data: map[string][]byte{"unrelated/keep": []byte("keep")}}
	task, _ := s.Submit(context.Background(), "owner", "expiry", "image", "model", []byte(`{}`))
	e, err := New(context.Background(), s, objects, func(context.Context, Task, []byte) (Generated, error) {
		return Generated{Data: []byte("image"), MIME: "image/png", Result: json.RawMessage(`{}`)}, nil
	}, 1, time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	waitTask(t, s, task.ID, "completed", "")
	if _, err = s.db.Exec("UPDATE media_tasks SET expires=? WHERE id=?", time.Now().Add(-time.Minute).Unix(), task.ID); err != nil {
		t.Fatal(err)
	}
	expired, err := s.Get(context.Background(), "owner", task.ID)
	if err != nil || expired.Status != "expired" || e.Decorate(expired).URL != "" {
		t.Fatal("expired URL exposed")
	}
	e.clean(context.Background())
	objects.mu.Lock()
	defer objects.mu.Unlock()
	if string(objects.data["unrelated/keep"]) != "keep" || len(objects.deleted) != 1 {
		t.Fatal("deletion escaped task ownership")
	}
}

// Package mediatask owns durable generation jobs and their R2 artifacts.
package mediatask

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

var ErrNotFound = errors.New("media task not found")
var ErrConflict = errors.New("idempotency key already used for a different request")
var ErrNotReady = errors.New("media task is still active")

type Artifact struct {
	URL    string `json:"url"`
	MIME   string `json:"mime_type"`
	Size   int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type Task struct {
	ID          string          `json:"id"`
	Kind        string          `json:"object"`
	Model       string          `json:"model"`
	Status      string          `json:"status"`
	Stage       string          `json:"stage"`
	CreatedAt   int64           `json:"created_at"`
	CompletedAt int64           `json:"completed_at,omitempty"`
	ExpiresAt   int64           `json:"expires_at,omitempty"`
	URL         string          `json:"url,omitempty"`
	Output      []Artifact      `json:"output"`
	Error       *Problem        `json:"error,omitempty"`
	Owner       string          `json:"-"`
	Idempotency string          `json:"-"`
	Hash        string          `json:"-"`
	Key         string          `json:"-"`
	MIME        string          `json:"-"`
	Size        int64           `json:"-"`
	SHA         string          `json:"-"`
	Result      json.RawMessage `json:"-"`
}

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Store struct {
	db  *sql.DB
	dir string
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", filepath.Join(dir, "media-tasks.db")+"?_journal_mode=WAL&_synchronous=FULL&_busy_timeout=10000")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dir: filepath.Join(dir, "media-task-spool")}
	if err = os.MkdirAll(s.dir, 0700); err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS media_tasks (
		id TEXT PRIMARY KEY, owner TEXT NOT NULL, idem TEXT NOT NULL, hash TEXT NOT NULL,
		kind TEXT NOT NULL, model TEXT NOT NULL, status TEXT NOT NULL, stage TEXT NOT NULL,
		created INTEGER NOT NULL, completed INTEGER NOT NULL DEFAULT 0, expires INTEGER NOT NULL DEFAULT 0,
		object_key TEXT NOT NULL DEFAULT '', mime TEXT NOT NULL DEFAULT '', bytes INTEGER NOT NULL DEFAULT 0,
		sha TEXT NOT NULL DEFAULT '', result BLOB, error_code TEXT NOT NULL DEFAULT '', error_message TEXT NOT NULL DEFAULT '',
		next_attempt INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0,
		UNIQUE(owner,idem));
		CREATE INDEX IF NOT EXISTS media_tasks_queue ON media_tasks(status,stage,next_attempt,created);`)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error                  { return s.db.Close() }
func (s *Store) path(id, suffix string) string { return filepath.Join(s.dir, id+suffix) }

func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	// Directory fsync makes the rename durable on Linux; Windows does not support it.
	if dir, e := os.Open(filepath.Dir(path)); e == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func (s *Store) Submit(ctx context.Context, owner, idem, kind, model string, payload []byte) (Task, error) {
	h := sha256.Sum256(append([]byte(kind+"\x00"+model+"\x00"), payload...))
	hash := hex.EncodeToString(h[:])
	if len(idem) > 200 {
		return Task{}, fmt.Errorf("idempotency key exceeds 200 bytes")
	}
	if idem == "" {
		idem = "auto-" + rand.Text()
	}
	id := "img_" + rand.Text()
	if kind == "video" {
		id = "vid_" + rand.Text()
	} else if kind == "audio" {
		id = "aud_" + rand.Text()
	}
	if err := atomicWrite(s.path(id, ".request"), payload); err != nil {
		return Task{}, err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO media_tasks(id,owner,idem,hash,kind,model,status,stage,created) VALUES(?,?,?,?,?,?,'queued','queued',?) ON CONFLICT(owner,idem) DO NOTHING`, id, owner, idem, hash, kind, model, time.Now().Unix())
	if err != nil {
		os.Remove(s.path(id, ".request"))
		return Task{}, err
	}
	t, err := s.ByIdempotency(ctx, owner, idem)
	if err == nil && t.ID != id {
		os.Remove(s.path(id, ".request"))
	}
	if err == nil && t.Hash != hash {
		return Task{}, ErrConflict
	}
	return t, err
}

const columns = `id,owner,idem,hash,kind,model,status,stage,created,completed,expires,object_key,mime,bytes,sha,result,error_code,error_message`

func scan(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var result []byte
	var code, message string
	err := row.Scan(&t.ID, &t.Owner, &t.Idempotency, &t.Hash, &t.Kind, &t.Model, &t.Status, &t.Stage, &t.CreatedAt, &t.CompletedAt, &t.ExpiresAt, &t.Key, &t.MIME, &t.Size, &t.SHA, &result, &code, &message)
	t.Result = json.RawMessage(result)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if code != "" {
		t.Error = &Problem{code, message}
	}
	t.Output = []Artifact{}
	if t.ExpiresAt > 0 && time.Now().Unix() >= t.ExpiresAt {
		t.Status = "expired"
		t.Stage = "expired"
	}
	return t, err
}
func (s *Store) Get(ctx context.Context, owner, id string) (Task, error) {
	return scan(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM media_tasks WHERE owner=? AND id=?", owner, id))
}
func (s *Store) ByIdempotency(ctx context.Context, owner, key string) (Task, error) {
	return scan(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM media_tasks WHERE owner=? AND idem=?", owner, key))
}
func (s *Store) List(ctx context.Context, owner, kind string) ([]Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+columns+" FROM media_tasks WHERE owner=? AND kind=? ORDER BY created DESC,id DESC LIMIT 100", owner, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Task{}
	for rows.Next() {
		t, e := scan(rows)
		if e != nil {
			return nil, e
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func (s *Store) claim(ctx context.Context) (Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	t, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM media_tasks WHERE (status='queued' OR (status='in_progress' AND stage='upload_pending')) AND next_attempt<=? ORDER BY created,id LIMIT 1", time.Now().Unix()))
	if err != nil {
		return t, err
	}
	stage := "generating"
	if t.Stage == "upload_pending" {
		stage = "uploading"
	}
	_, err = tx.ExecContext(ctx, "UPDATE media_tasks SET status='in_progress',stage=? WHERE id=?", stage, t.ID)
	if err == nil {
		err = tx.Commit()
	}
	t.Status = "in_progress"
	t.Stage = stage
	return t, err
}

func (s *Store) fail(t Task, status, code, message string) error {
	_, err := s.db.Exec("UPDATE media_tasks SET status=?,stage=?,error_code=?,error_message=? WHERE id=?", status, status, code, message, t.ID)
	if err == nil && status == "failed" {
		_ = os.Remove(s.path(t.ID, ".request"))
	}
	return err
}

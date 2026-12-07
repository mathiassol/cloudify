package backup

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

// Cloudify drives restic (https://restic.net) for off-site backups: client-
// side encryption, content-defined deduplication, S3/SFTP/local repositories,
// retention and integrity checks. The binary is pinned and its checksum is
// built in (taken from restic's SHA256SUMS, verified against the release
// signing key CF8F 18F2 8445 7597 3F79 D4E1 91A6 868B D3F7 A907).
const resticVersion = "0.20.0"

var resticSHA256 = map[string]string{
	"amd64": "0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7",
	"arm64": "1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef",
}

// ResticDownloadBase can be overridden (tests, mirrors).
var ResticDownloadBase = "https://github.com/restic/restic/releases/download"

var resticMu sync.Mutex

// resticPath returns a verified restic binary, downloading it if needed.
// A restic already on PATH is used when RESTIC_BINARY points to it.
func resticPath(ctx context.Context, dataDir string) (string, error) {
	if p := os.Getenv("RESTIC_BINARY"); p != "" {
		return p, nil
	}
	resticMu.Lock()
	defer resticMu.Unlock()
	dst := filepath.Join(dataDir, "bin", "restic-"+resticVersion)
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	want, ok := resticSHA256[runtime.GOARCH]
	if !ok {
		return "", fmt.Errorf("backups are not available on %s", runtime.GOARCH)
	}
	u := fmt.Sprintf("%s/v%s/restic_%s_linux_%s.bz2", ResticDownloadBase, resticVersion, resticVersion, runtime.GOARCH)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download restic: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("download restic: HTTP %d", resp.StatusCode)
	}
	compressed, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(compressed)
	if hex.EncodeToString(sum[:]) != want {
		return "", errors.New("restic download does not match its pinned checksum; refusing to use it")
	}
	bin, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(compressed)))
	if err != nil {
		return "", fmt.Errorf("unpack restic: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := fsutil.WriteFile(dst, bin, 0o755); err != nil {
		return "", err
	}
	return dst, nil
}

// repo is a configured restic repository.
type repo struct {
	bin      string
	location string   // e.g. s3:https://host/bucket/prefix, sftp:…, /mnt/backups/cloudify
	env      []string // credentials
	cacheDir string
	extra    []string // extra global flags (sftp command)
}

func (r *repo) cmd(ctx context.Context, args ...string) *exec.Cmd {
	full := append([]string{"--repo", r.location, "--cache-dir", r.cacheDir, "--retry-lock", "10m"}, r.extra...)
	full = append(full, args...)
	c := exec.CommandContext(ctx, r.bin, full...)
	c.Env = append(os.Environ(), r.env...)
	// Leave CPU for the pods: restic uses every core by default.
	c.Env = append(c.Env, fmt.Sprintf("GOMAXPROCS=%d", max(1, runtime.NumCPU()/2)))
	c.WaitDelay = 10 * time.Second
	return c
}

// run executes restic and returns stdout; errors carry restic's message.
func (r *repo) run(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := r.cmd(ctx, args...)
	var out bytes.Buffer
	w := &stderrWatch{cancel: cancel}
	c.Stdout, c.Stderr = &out, w
	if err := c.Run(); err != nil {
		if w.fatal != nil {
			return out.Bytes(), w.fatal
		}
		return out.Bytes(), resticError(err, w.String())
	}
	return out.Bytes(), nil
}

// stderrWatch collects restic's stderr and stops it early on errors that
// retrying cannot fix: restic retries most storage errors for many minutes,
// including a missing bucket or a rejected key.
type stderrWatch struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	line   []byte
	cancel context.CancelFunc
	fatal  error
}

func (w *stderrWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() < 64<<10 {
		w.buf.Write(p)
	}
	for _, b := range p {
		if b != '\n' {
			if len(w.line) < 4096 {
				w.line = append(w.line, b)
			}
			continue
		}
		if w.fatal == nil {
			if err := permanent(string(w.line)); err != nil {
				w.fatal = err
				w.cancel()
			}
		}
		w.line = w.line[:0]
	}
	return len(p), nil
}

func (w *stderrWatch) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// permanent recognises a retry message about an error that will not go away.
func permanent(line string) error {
	// "Stat(<config/>) returned error, retrying after 1.2s: Stat: The specified bucket does not exist."
	i := strings.Index(line, "retrying after")
	if i < 0 {
		return nil
	}
	msg := line[i:]
	if j := strings.Index(msg, ": "); j >= 0 {
		msg = strings.TrimSpace(msg[j+2:])
	}
	switch {
	case strings.Contains(line, "bucket does not exist"), strings.Contains(line, "NoSuchBucket"):
		return ErrNoRepo
	case strings.Contains(line, "InvalidAccessKeyId"), strings.Contains(line, "SignatureDoesNotMatch"),
		strings.Contains(line, "AccessDenied"), strings.Contains(line, "Access Denied"),
		strings.Contains(line, "InvalidToken"), strings.Contains(line, "Unauthorized"):
		return fmt.Errorf("restic: access denied: %s", msg)
	case strings.Contains(line, "no such host"):
		return fmt.Errorf("restic: no such host: %s", msg)
	}
	return nil
}

// ErrNoRepo means the location exists but holds no repository yet.
var ErrNoRepo = errors.New("no restic repository at this location")

// ErrWrongPassword means the repository exists but the password is wrong.
var ErrWrongPassword = errors.New("a repository exists here but the password does not open it")

func resticError(err error, stderr string) error {
	msg := strings.TrimSpace(stderr)
	lines := strings.Split(msg, "\n")
	for _, l := range lines {
		l = strings.TrimSpace(l)
		switch {
		case strings.Contains(l, "wrong password or no key found"):
			return ErrWrongPassword
		case strings.Contains(l, "repository does not exist"), strings.Contains(l, "Is there a repository at the following location"), strings.Contains(l, "bucket does not exist"),
			strings.Contains(l, "unable to open config file"):
			return ErrNoRepo
		}
	}
	// The last meaningful line usually says what went wrong.
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" && !strings.HasPrefix(l, "Fatal: ") {
			return fmt.Errorf("restic: %s", l)
		} else if strings.HasPrefix(l, "Fatal: ") {
			return fmt.Errorf("restic: %s", strings.TrimPrefix(l, "Fatal: "))
		}
	}
	return fmt.Errorf("restic: %v", err)
}

// open checks that the repository exists and the password works; with
// create it initialises a new repository at an empty location.
func (r *repo) open(ctx context.Context, create bool) (created bool, err error) {
	_, err = r.run(ctx, "cat", "config")
	if err == nil {
		return false, nil
	}
	if errors.Is(err, ErrNoRepo) && create {
		if _, err := r.run(ctx, "init"); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, err
}

// summary is restic backup's final JSON message.
type summary struct {
	MessageType         string  `json:"message_type"`
	FilesNew            int     `json:"files_new"`
	FilesChanged        int     `json:"files_changed"`
	DataAdded           int64   `json:"data_added"`
	DataAddedPacked     int64   `json:"data_added_packed"`
	TotalFilesProcessed int     `json:"total_files_processed"`
	TotalBytesProcessed int64   `json:"total_bytes_processed"`
	TotalDuration       float64 `json:"total_duration"`
	SnapshotID          string  `json:"snapshot_id"`
}

// backup runs restic backup and returns its summary.
func (r *repo) backup(ctx context.Context, host string, tags []string, paths []string) (*summary, error) {
	return r.backupExcept(ctx, host, tags, paths, nil)
}

// backupExcept is backup leaving out paths matching the exclude patterns.
func (r *repo) backupExcept(ctx context.Context, host string, tags []string, paths, exclude []string) (*summary, error) {
	args := []string{"backup", "--json", "--host", host}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	for _, e := range exclude {
		args = append(args, "--exclude", e)
	}
	args = append(args, paths...)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := r.cmd(ctx, args...)
	errb := &stderrWatch{cancel: cancel}
	c.Stderr = errb
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	var sum *summary
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if bytes.Contains(line, []byte(`"message_type":"summary"`)) {
			var s summary
			if json.Unmarshal(line, &s) == nil {
				sum = &s
			}
		}
	}
	if err := c.Wait(); err != nil {
		// Exit code 3: some files could not be read, but a snapshot was made.
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 && sum != nil && sum.SnapshotID != "" {
			return sum, nil
		}
		if errb.fatal != nil {
			return nil, errb.fatal
		}
		return nil, resticError(err, errb.String())
	}
	if sum == nil || sum.SnapshotID == "" {
		return nil, errors.New("restic finished without creating a snapshot")
	}
	return sum, nil
}

// Snapshot is a restic snapshot as Cloudify shows it.
type Snapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"shortId"`
	Time     time.Time `json:"time"`
	Host     string    `json:"host"`
	Tags     []string  `json:"tags"`
	Paths    []string  `json:"paths"`
	Size     int64     `json:"size,omitempty"`
	Files    int       `json:"files,omitempty"`
	Added    int64     `json:"added,omitempty"`
	Hostname string    `json:"-"`
}

func (r *repo) snapshots(ctx context.Context, host string, tags []string) ([]Snapshot, error) {
	args := []string{"snapshots", "--json"}
	if host != "" {
		args = append(args, "--host", host)
	}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	out, err := r.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID      string    `json:"id"`
		ShortID string    `json:"short_id"`
		Time    time.Time `json:"time"`
		Host    string    `json:"hostname"`
		Tags    []string  `json:"tags"`
		Paths   []string  `json:"paths"`
		Summary *struct {
			TotalBytesProcessed int64 `json:"total_bytes_processed"`
			TotalFilesProcessed int   `json:"total_files_processed"`
			DataAdded           int64 `json:"data_added"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("restic snapshots: %v", err)
	}
	res := make([]Snapshot, 0, len(raw))
	for _, s := range raw {
		v := Snapshot{ID: s.ID, ShortID: s.ShortID, Time: s.Time, Host: s.Host, Tags: s.Tags, Paths: s.Paths}
		if s.Summary != nil {
			v.Size, v.Files, v.Added = s.Summary.TotalBytesProcessed, s.Summary.TotalFilesProcessed, s.Summary.DataAdded
		}
		res = append(res, v)
	}
	return res, nil
}

// Retention keeps the newest snapshots per period.
type Retention struct {
	Last    int `json:"last,omitempty"`
	Daily   int `json:"daily,omitempty"`
	Weekly  int `json:"weekly,omitempty"`
	Monthly int `json:"monthly,omitempty"`
}

func (r *repo) forget(ctx context.Context, host string, tags []string, keep Retention, prune bool) error {
	args := []string{"forget", "--host", host, "--group-by", "host,tags"}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	if keep.Last < 1 {
		keep.Last = 1 // never forget the newest backup
	}
	args = append(args, "--keep-last", fmt.Sprint(keep.Last))
	if keep.Daily > 0 {
		args = append(args, "--keep-daily", fmt.Sprint(keep.Daily))
	}
	if keep.Weekly > 0 {
		args = append(args, "--keep-weekly", fmt.Sprint(keep.Weekly))
	}
	if keep.Monthly > 0 {
		args = append(args, "--keep-monthly", fmt.Sprint(keep.Monthly))
	}
	if prune {
		args = append(args, "--prune")
	}
	_, err := r.run(ctx, args...)
	return err
}

func (r *repo) restore(ctx context.Context, snapshot, target string, includes []string) error {
	args := []string{"restore", snapshot, "--target", target}
	for _, i := range includes {
		args = append(args, "--include", i)
	}
	_, err := r.run(ctx, args...)
	return err
}

// check verifies the repository structure and a sample of the data.
func (r *repo) check(ctx context.Context, readSubset string) error {
	args := []string{"check"}
	if readSubset != "" {
		args = append(args, "--read-data-subset", readSubset)
	}
	_, err := r.run(ctx, args...)
	return err
}

func (r *repo) prune(ctx context.Context) error {
	_, err := r.run(ctx, "prune")
	return err
}

// stats returns the repository's stored size (after dedup and compression).
func (r *repo) stats(ctx context.Context) (int64, error) {
	out, err := r.run(ctx, "stats", "--json", "--mode", "raw-data")
	if err != nil {
		return 0, err
	}
	var s struct {
		TotalSize int64 `json:"total_size"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return 0, err
	}
	return s.TotalSize, nil
}

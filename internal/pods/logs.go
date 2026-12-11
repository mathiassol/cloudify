package pods

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// tailLines returns the last n lines of a file. Sandbox pods write their
// log folder themselves, so a link (to a server file) is not followed.
func tailLines(path string, n int) ([]byte, int64, error) {
	f, err := rt.OpenNoFollow(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := st.Size()
	const chunk = 64 << 10
	var buf []byte
	pos := size
	for pos > 0 && bytes.Count(buf, []byte{'\n'}) <= n {
		read := int64(chunk)
		if pos < read {
			read = pos
		}
		pos -= read
		b := make([]byte, read)
		if _, err := f.ReadAt(b, pos); err != nil && err != io.EOF {
			return nil, 0, err
		}
		buf = append(b, buf...)
		if len(buf) > 16<<20 {
			break
		}
	}
	lines := bytes.Split(buf, []byte{'\n'})
	if len(lines) > n+1 {
		lines = lines[len(lines)-n-1:]
		if pos > 0 || len(lines) > 0 {
			// drop potential partial first line when we did not read from start
		}
	}
	return bytes.Join(lines, []byte{'\n'}), size, nil
}

// handleLogs returns the console log. ?tail=N (default 300); ?follow=1
// streams new output as chunked text until the client disconnects.
func (m *Module) handleLogs(w http.ResponseWriter, r *http.Request) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	rtm, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if n <= 0 || n > 20000 {
		n = 300
	}
	path := rtm.LogPath(p.Name)
	data, offset, err := tailLines(path, n)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = w.Write(data)
	if r.URL.Query().Get("follow") != "1" {
		return nil
	}
	fl, _ := w.(http.Flusher)
	if fl != nil {
		fl.Flush()
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-t.C:
		}
		f, err := rt.OpenNoFollow(path, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		st, err := f.Stat()
		if err != nil || st.Size() == offset {
			f.Close()
			continue
		}
		if st.Size() < offset { // rotated/truncated
			offset = 0
		}
		_, _ = f.Seek(offset, io.SeekStart)
		nr, _ := io.Copy(w, io.LimitReader(f, 4<<20))
		f.Close()
		offset += nr
		if fl != nil {
			fl.Flush()
		}
	}
}

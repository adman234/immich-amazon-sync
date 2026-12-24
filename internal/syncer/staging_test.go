package syncer_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
	"github.com/thedavidweng/immich-amazon-sync/internal/syncer"
)

func TestSkippedStagedVideoReleasesQuotaButUncertainUploadKeepsEvidence(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		for _, excluded := range []bool{false, true} {
			t.Run(map[bool]string{false: "rejected", true: "uncertain"}[uncertain], func(t *testing.T) {
				dir := t.TempDir()
				store, err := syncer.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				a := photo("video")
				a.Kind, a.MIME = "VIDEO", "video/mp4"
				s := &sourceFake{identity: "source", pages: map[string]bridge.Page{"": {Assets: []bridge.Asset{a}}}, data: map[string]string{"video": "hello"}}
				d := &targetFake{identity: "target"}
				calls := 0
				d.upload = func(context.Context, bridge.Content, io.Reader) (bridge.Node, error) {
					calls++
					code := bridge.RateLimit
					if uncertain {
						code = bridge.Unconfirmed
					}
					return bridge.Node{}, &bridge.Error{Code: code}
				}
				opts := options()
				opts.Filters.MediaTypes, opts.MaxStagingFiles = []string{"image", "video"}, 1
				e := engine(t, store, s, d, opts)
				if err := e.Once(t.Context()); err == nil {
					t.Fatal("upload fault was hidden")
				}
				opts.Filters.MediaTypes = []string{"image"}
				if excluded {
					a.ExcludedReason, a.SHA1, a.FileModifiedAt = "offline", "", time.Now()
					s.pages[""] = bridge.Page{Assets: []bridge.Asset{a}}
				}
				e = engine(t, store, s, d, opts)
				if err := e.Retry(t.Context()); err != nil {
					t.Fatal(err)
				}
				err = e.Once(t.Context())
				files, readErr := os.ReadDir(filepath.Join(dir, "staging"))
				if readErr != nil {
					t.Fatal(readErr)
				}
				st := status(t, e)
				if uncertain {
					if len(files) != 1 || st.Unconfirmed != 1 || calls != 1 {
						t.Fatalf("lost uncertain evidence: %+v files=%d calls=%d", st, len(files), calls)
					}
				} else if err != nil || len(files) != 0 || st.Skipped != 1 {
					t.Fatalf("skip retained stage: %+v files=%d err=%v", st, len(files), err)
				}
			})
		}
	}
}

// Uncertain uploads keep their staged original indefinitely. They must not hold
// the file slots that every other upload needs, including after a restart.
func TestUncertainUploadsDoNotBlockTheQueue(t *testing.T) {
	dir := t.TempDir()
	s := &sourceFake{identity: "source", data: map[string]string{}}
	var assets []bridge.Asset
	for _, id := range []string{"a-lost", "b-lost", "c-good", "d-good", "e-good"} {
		a := photo(id)
		a.SHA1 = ""
		assets, s.data[id] = append(assets, a), id[:5]
	}
	s.pages = map[string]bridge.Page{"": {Assets: assets}}
	posts := map[string]int{}
	d := &targetFake{identity: "target"}
	d.find = func(context.Context, bridge.Content) ([]bridge.Node, error) { return nil, nil }
	d.upload = func(_ context.Context, c bridge.Content, r io.Reader) (bridge.Node, error) {
		data, err := io.ReadAll(r)
		if err != nil {
			return bridge.Node{}, err
		}
		posts[string(data)]++
		if strings.HasSuffix(string(data), "los") {
			return bridge.Node{}, &bridge.Error{Code: bridge.Unavailable}
		}
		n := bridge.Node{ID: c.Name, Name: c.Name, MD5: c.MD5, Size: c.Size}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.nodes = append(d.nodes, n)
		return n, nil
	}
	opts := options()
	opts.Workers, opts.MaxStagingFiles = 1, 1
	for range 2 {
		store, err := syncer.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		e := engine(t, store, s, d, opts)
		if err := e.Retry(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = e.Once(t.Context())
		st := status(t, e)
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		if st.Confirmed != 3 || st.Unconfirmed != 2 || st.Pending != 0 {
			t.Fatalf("uncertain uploads blocked the queue: %+v", st)
		}
	}
	for data, count := range posts {
		if count != 1 {
			t.Fatalf("%s was posted %d times", data, count)
		}
	}
	if stagingFiles(t, dir) != 2 {
		t.Fatal("uncertain uploads lost their staging evidence")
	}
}

package syncer_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
	"github.com/thedavidweng/immich-amazon-sync/internal/syncer"
)

// clashTarget refuses a name it already holds, as Amazon Photos does.
func clashTarget(proof bool) (*targetFake, *[]string) {
	d := &targetFake{identity: "target"}
	var names []string
	d.upload = func(_ context.Context, c bridge.Content, r io.Reader) (bridge.Node, error) {
		data, err := io.ReadAll(r)
		if err != nil || int64(len(data)) != c.Size {
			return bridge.Node{}, &bridge.Error{Code: bridge.Protocol}
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		names = append(names, c.Name)
		for _, n := range d.nodes {
			if strings.EqualFold(n.Name, c.Name) {
				return bridge.Node{}, &bridge.Error{Code: bridge.Conflict, NameTaken: proof}
			}
		}
		n := bridge.Node{ID: "node-" + c.MD5, Name: c.Name, MD5: c.MD5, Size: c.Size}
		d.nodes = append(d.nodes, n)
		return n, nil
	}
	return d, &names
}

func TestNameClashUploadsUnderADerivedName(t *testing.T) {
	for name, proof := range map[string]bool{"target evidence": true, "ledger evidence": false} {
		t.Run(name, func(t *testing.T) {
			one, two := photo("one"), photo("two")
			one.Name, two.Name = "image.jpg", "Image.jpg"
			s := &sourceFake{identity: "source", pages: map[string]bridge.Page{"": {Assets: []bridge.Asset{one, two}}},
				data: map[string]string{"one": "hello", "two": "world"}}
			one.SHA1, two.SHA1 = "", ""
			s.pages[""] = bridge.Page{Assets: []bridge.Asset{one, two}}
			d, names := clashTarget(proof)
			opts := options()
			opts.Workers = 1
			store, err := syncer.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			e := engine(t, store, s, d, opts)
			if err := e.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := e.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
			if st := status(t, e); st.Confirmed != 2 || st.Unconfirmed != 0 {
				t.Fatalf("status=%+v", st)
			}
			// MD5 of "world" starts with 7d793037.
			if got := strings.Join(*names, "|"); got != "image.jpg|Image.jpg|Image (7d793037).jpg" {
				t.Fatalf("names=%s", got)
			}
		})
	}
}

func TestUnprovenConflictKeepsItsCodeAndIsNotRepeated(t *testing.T) {
	a := photo("one")
	a.Name = "image.jpg"
	s := &sourceFake{identity: "source", pages: map[string]bridge.Page{"": {Assets: []bridge.Asset{a}}},
		data: map[string]string{"one": "hello"}}
	d, names := clashTarget(false)
	d.nodes = []bridge.Node{{ID: "foreign", Name: "image.jpg", MD5: "unknown", Size: 9}}
	store, err := syncer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	e := engine(t, store, s, d, options())
	for range 6 {
		_ = e.Once(t.Context())
	}
	st := status(t, e)
	if len(*names) != 1 || st.Unconfirmed != 1 || st.Errors[bridge.Conflict] != 1 || st.Errors[bridge.Unconfirmed] != 0 {
		t.Fatalf("uploads=%d status=%+v", len(*names), st)
	}
}

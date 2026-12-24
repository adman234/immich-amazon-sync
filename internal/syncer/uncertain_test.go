package syncer_test

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
	"github.com/thedavidweng/immich-amazon-sync/internal/syncer"
)

type uncertainFixture struct {
	store  *syncer.Store
	engine *syncer.Engine
	target *targetFake
	now    time.Time
	finds  int
	posts  map[string]int
	// broken makes the upload of "alost" end without an answer.
	broken bool
	lost   bridge.Content
}

func uncertainSetup(t *testing.T, budget int64, ids ...string) *uncertainFixture {
	t.Helper()
	f := &uncertainFixture{now: time.Now(), posts: map[string]int{}, broken: true, target: &targetFake{identity: "target"}}
	s := &sourceFake{identity: "source", data: map[string]string{}}
	var assets []bridge.Asset
	for _, id := range ids {
		a := photo(id)
		a.SHA1 = ""
		assets, s.data[id] = append(assets, a), id
	}
	s.pages = map[string]bridge.Page{"": {Assets: assets}}
	f.target.find = func(_ context.Context, c bridge.Content) ([]bridge.Node, error) {
		f.target.mu.Lock()
		defer f.target.mu.Unlock()
		if f.lost.MD5 == c.MD5 {
			f.finds++
		}
		for _, n := range f.target.nodes {
			if n.MD5 == c.MD5 {
				return []bridge.Node{n}, nil
			}
		}
		return nil, nil
	}
	f.target.upload = func(_ context.Context, c bridge.Content, r io.Reader) (bridge.Node, error) {
		data, err := io.ReadAll(r)
		if err != nil {
			return bridge.Node{}, err
		}
		f.posts[string(data)]++
		if f.broken && string(data) == "alost" {
			f.lost = c
			return bridge.Node{}, &bridge.Error{Code: bridge.Unavailable}
		}
		return f.add(c), nil
	}
	opts := options()
	opts.Workers, opts.MaxStagingFiles, opts.MaxStagingBytes = 1, 1, budget
	opts.Now = func() time.Time { return f.now }
	store, err := syncer.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.store, f.engine = store, engine(t, store, s, f.target, opts)
	return f
}

func (f *uncertainFixture) add(c bridge.Content) bridge.Node {
	f.target.mu.Lock()
	defer f.target.mu.Unlock()
	n := bridge.Node{ID: "node-" + c.Name, Name: c.Name, MD5: c.MD5, Size: c.Size}
	f.target.nodes = append(f.target.nodes, n)
	return n
}

// exhaust runs until the uncertain upload has used up its attempts.
func (f *uncertainFixture) exhaust(t *testing.T) {
	t.Helper()
	for range 8 {
		_ = f.engine.Once(t.Context())
		f.now = f.now.Add(time.Minute)
	}
}

func TestUncertainEvidenceDoesNotUseTheTransferBytes(t *testing.T) {
	// One original fills the whole budget, so the evidence of the first upload
	// would leave no room for the others.
	f := uncertainSetup(t, 5, "alost", "bgood", "cgood")
	f.exhaust(t)
	if st := status(t, f.engine); st.Confirmed != 2 || st.Unconfirmed != 1 || st.Pending != 0 {
		t.Fatalf("evidence blocked the queue: %+v", st)
	}
}

func TestExhaustedUncertainUploadIsLookedUpDaily(t *testing.T) {
	f := uncertainSetup(t, 1024, "alost")
	f.exhaust(t)
	used := f.finds
	f.exhaust(t)
	if f.finds != used {
		t.Fatalf("lookups continued within the day: %d then %d", used, f.finds)
	}
	f.now = f.now.Add(25 * time.Hour)
	f.exhaust(t)
	if f.finds != used+1 || f.posts["alost"] != 1 {
		t.Fatalf("daily lookups=%d uploads=%d", f.finds-used, f.posts["alost"])
	}
	f.add(f.lost)
	f.now = f.now.Add(25 * time.Hour)
	_ = f.engine.Once(t.Context())
	if st := status(t, f.engine); st.Unconfirmed != 0 || st.Confirmed+st.Existing != 1 || f.posts["alost"] != 1 {
		t.Fatalf("a copy added by hand was not found: %+v", st)
	}
}

func TestUncertainUploadIsResentOnlyOnRequestAndOnlyWithoutACopy(t *testing.T) {
	for _, tc := range []struct {
		name            string
		copied, resend  bool
		uploads, remain int
	}{
		{"recheck never uploads", false, false, 1, 1},
		{"resend uploads a missing original", false, true, 2, 0},
		{"resend reuses a copy", true, true, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := uncertainSetup(t, 1024, "alost")
			f.exhaust(t)
			f.broken = false
			items, err := f.store.Uncertain(t.Context(), "account")
			if err != nil || len(items) != 1 || items[0].ID != "alost" || !items[0].Resendable || items[0].Size != 5 {
				t.Fatalf("list=%+v err=%v", items, err)
			}
			if tc.copied {
				f.add(f.lost)
			}
			var ids []string
			if tc.resend {
				ids = []string{"alost", "unknown"}
			}
			if err := f.engine.ResolveUncertain(t.Context(), !tc.resend, ids); err != nil {
				t.Fatal(err)
			}
			finds := f.finds
			f.exhaust(t)
			st := status(t, f.engine)
			if f.finds == finds || f.posts["alost"] != tc.uploads || st.Unconfirmed != tc.remain || st.Confirmed+st.Existing != 1-tc.remain {
				t.Fatalf("lookups=%d uploads=%d status=%+v", f.finds-finds, f.posts["alost"], st)
			}
		})
	}
}

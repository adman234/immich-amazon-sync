package amazon_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/thedavidweng/amazon-photos/pkg/aphotos"
	"github.com/thedavidweng/immich-amazon-sync/internal/bridge"
)

func TestUploadConflictReportsOnlyAProvenNameClash(t *testing.T) {
	other := strings.ReplaceAll(nodeJSON, "900150983cd24fb0d6963f7d28e17f72", "d41d8cd98f00b204e9800998ecf8427e")
	for name, tc := range map[string]struct {
		holder string
		taken  bool
	}{
		"other content":      {other, true},
		"other letter case":  {strings.ReplaceAll(other, "photo.jpg", "Photo.JPG"), true},
		"same content":       {nodeJSON, false},
		"other name":         {strings.ReplaceAll(other, "photo.jpg", "else.jpg"), false},
		"other folder":       {strings.ReplaceAll(other, `["root-account-a"]`, `["folder"]`), false},
		"no digest":          {strings.ReplaceAll(other, `"md5":"d41d8cd98f00b204e9800998ecf8427e",`, ""), false},
		"nothing found":      {"", false},
		"two files returned": {other + "," + strings.ReplaceAll(other, "node-a", "node-b"), false},
	} {
		t.Run(name, func(t *testing.T) {
			posts := 0
			c := newClient(t, aphotos.RegionUS, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/upload":
					posts++
					w.WriteHeader(http.StatusConflict)
					_, _ = fmt.Fprint(w, `{"message":"name exists"}`)
				case r.URL.Query().Get("filters") == "isRoot:true":
					_, _ = fmt.Fprint(w, `{"data":[`+rootJSON+`],"count":1}`)
				default:
					count := strings.Count(tc.holder, `"id"`)
					_, _ = fmt.Fprintf(w, `{"data":[%s],"count":%d}`, tc.holder, count)
				}
			})
			_, err := c.Upload(t.Context(), bridge.Content{Name: "photo.jpg", Size: 3, MD5: "900150983cd24fb0d6963f7d28e17f72"}, strings.NewReader("abc"))
			remote, ok := errors.AsType[*bridge.Error](err)
			if !ok || remote.Code != bridge.Conflict || remote.NameTaken != tc.taken || posts != 1 {
				t.Fatalf("err=%+v posts=%d", err, posts)
			}
		})
	}
}

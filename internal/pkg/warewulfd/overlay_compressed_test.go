package warewulfd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"testing"

	"github.com/stretchr/testify/assert"

	warewulfconf "github.com/warewulf/warewulf/internal/pkg/config"
	"github.com/warewulf/warewulf/internal/pkg/testenv"
)

// A build publishes only the compressed overlay image; the uncompressed cpio
// archive is staging and is removed. Serving must therefore depend only on the
// compressed file being present.
//
// This is the regression test for the outage that stranded prod101's encode
// nodes: sendResponse tested util.IsFile() against the *uncompressed* name
// before the compress switch had a chance to append ".gz", so a node correctly
// requesting compress=gz got a 404 for an image that was present and servable.
// Nodes already running were unaffected — they serve their root from RAM — so
// the breakage stayed invisible until a node rebooted, and then that node
// PXE-looped forever: kernel and image fetched fine, system overlay 404.
func Test_HandleOverlay_CompressedOnly(t *testing.T) {
	env := testenv.New(t)
	defer env.RemoveAll()

	env.WriteFile("/etc/warewulf/nodes.conf", `nodeprofiles:
  default:
    image name: suse
nodes:
  n1:
    network devices:
      default:
        hwaddr: 00:00:00:ff:ff:ff
    profiles:
    - default`)

	assert.NoError(t, LoadNodeDB())

	conf := warewulfconf.Get()
	secureFalse := false
	conf.Warewulf.SecureP = &secureFalse
	// Pin the fixtures: with autobuild on, the handler would rebuild the overlay
	// and overwrite them, so the test would exercise the builder rather than the
	// serving logic it is about.
	autobuildFalse := false
	conf.Warewulf.AutobuildOverlaysP = &autobuildFalse

	dir := path.Join(conf.Paths.OverlayProvisiondir(), "n1")
	assert.NoError(t, os.MkdirAll(dir, 0o700))

	// Only the compressed images exist, exactly as after a real build. The
	// contents need not be valid gzip: warewulfd streams the file through
	// untouched, and the node decompresses it.
	assert.NoError(t, os.WriteFile(path.Join(dir, "__SYSTEM__.img.gz"), []byte("system overlay gz"), 0o644))
	assert.NoError(t, os.WriteFile(path.Join(dir, "__RUNTIME__.img.gz"), []byte("runtime overlay gz"), 0o644))

	tests := []struct {
		description string
		url         string
		handler     func(http.ResponseWriter, *http.Request)
		body        string
		status      int
	}{
		{
			description: "system overlay served when only the compressed image exists",
			url:         "/system/00:00:00:ff:ff:ff?compress=gz",
			handler:     HandleSystemOverlay,
			body:        "system overlay gz",
			status:      200,
		},
		{
			description: "runtime overlay served when only the compressed image exists",
			url:         "/runtime/00:00:00:ff:ff:ff?compress=gz",
			handler:     HandleRuntimeOverlay,
			body:        "runtime overlay gz",
			status:      200,
		},
		{
			description: "uncompressed request 404s when only the compressed image exists",
			url:         "/system/00:00:00:ff:ff:ff",
			handler:     HandleSystemOverlay,
			status:      404,
		},
		{
			description: "unknown compression is rejected",
			url:         "/system/00:00:00:ff:ff:ff?compress=lz4",
			handler:     HandleSystemOverlay,
			status:      404,
		},
	}

	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.url, nil)
			req.RemoteAddr = "10.10.10.10:9873"
			w := httptest.NewRecorder()
			tt.handler(w, req)
			res := w.Result()
			defer func() { _ = res.Body.Close() }()

			data, err := io.ReadAll(res.Body)
			assert.NoError(t, err)
			assert.Equal(t, tt.status, res.StatusCode)
			if tt.body != "" {
				assert.Equal(t, tt.body, string(data))
			}
		})
	}
}

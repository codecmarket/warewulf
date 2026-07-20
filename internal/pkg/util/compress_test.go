package util_test

import (
	"compress/gzip"

	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/warewulf/warewulf/internal/pkg/util"
)

// gunzip returns the decompressed contents of a .gz file, failing the test if
// the file is missing, truncated, or otherwise not a complete gzip stream.
func gunzip(t *testing.T, name string) []byte {
	t.Helper()

	f, err := os.Open(name)
	if !assert.NoError(t, err) {
		return nil
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if !assert.NoError(t, err) {
		return nil
	}
	defer func() { _ = gz.Close() }()

	content, err := io.ReadAll(gz)
	assert.NoError(t, err)
	return content
}

// A build is expected to overwrite the output of a previous build. This is the
// regression test for the failure that broke the prod101 encode-worker deploy:
// FileGz used to delete the existing .gz and then run `gzip --keep`, so if
// anything recreated the output in that window, gzip prompted "already exists;
// do you wish to overwrite" — and with stdin closed, as under systemd or a CI
// runner, it declined and exited 2, failing the whole overlay build.
func Test_FileGz_ExistingOutputIsReplaced(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "image.img")
	dst := src + ".gz"

	assert.NoError(t, os.WriteFile(src, []byte("payload"), 0o644))
	// Stand in for the output a concurrent builder just published.
	assert.NoError(t, os.WriteFile(dst, []byte("stale"), 0o644))

	assert.NoError(t, util.FileGz(src))
	assert.Equal(t, []byte("payload"), gunzip(t, dst))

	// The source is the caller's to manage and must survive compression.
	assert.FileExists(t, src)
}

// Concurrent builders compressing the same image must all succeed. On a
// Warewulf controller this happens routinely: `wwctl overlay build` during a
// rollout overlaps warewulfd rebuilding the same node's overlay on demand,
// because restarting wwclient makes every node re-poll. Both reach the same
// fixed path under the provision store.
//
// This is the regression test proper. Against the previous implementation --
// remove the existing .gz, then run `gzip --keep` -- a builder that lost the
// race found the output recreated underneath it, and gzip asked whether to
// overwrite. With stdin closed, as under systemd or a CI runner, it declined
// and exited 2, which failed the entire overlay build.
func Test_FileGz_ConcurrentBuildersOfSameSource(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "image.img")

	// Large enough that compression takes long enough for the builders to
	// genuinely overlap rather than serialize by luck.
	payload := make([]byte, 8<<20)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	assert.NoError(t, os.WriteFile(src, payload, 0o644))

	const builders = 16
	var wg sync.WaitGroup
	errs := make([]error, builders)

	for i := range builders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = util.FileGz(src)
		}()
	}
	wg.Wait()

	for i, err := range errs {
		assert.NoError(t, err, "builder %d", i)
	}

	// Whichever builder landed last, the published file is a complete archive
	// and never a splice of two concurrent writes.
	assert.Equal(t, payload, gunzip(t, src+".gz"))

	// No staging files may be left behind in the provision store.
	entries, err := os.ReadDir(dir)
	assert.NoError(t, err)
	assert.Len(t, entries, 2, "expected only image.img and image.img.gz")
}

// The published image must be world-readable: warewulfd serves it to booting
// nodes, and os.CreateTemp makes files 0600 by default.
func Test_FileGz_OutputIsReadable(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "image.img")

	assert.NoError(t, os.WriteFile(src, []byte("payload"), 0o644))
	assert.NoError(t, util.FileGz(src))

	info, err := os.Stat(src + ".gz")
	assert.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}

// A failed compression must not leave a partial file at the destination, since
// warewulfd would serve it to a booting node as though it were complete.
func Test_FileGz_FailureLeavesNoPartialOutput(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "missing.img")

	assert.Error(t, util.FileGz(src))
	assert.NoFileExists(t, src+".gz")

	entries, err := os.ReadDir(dir)
	assert.NoError(t, err)
	assert.Empty(t, entries, "temporary files should be cleaned up on failure")
}

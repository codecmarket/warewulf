package util

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/warewulf/warewulf/internal/pkg/wwlog"
)

func FirstError(errs ...error) (err error) {
	for _, e := range errs {
		if err == nil {
			err = e
		} else if e != nil {
			wwlog.ErrorExc(e, "Unhandled error")
		}
	}

	return
}

func DirModTime(path string) (time.Time, error) {
	var lastTime time.Time
	err := filepath.Walk(path, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		fi, err := os.Stat(path)
		if err != nil {
			return nil
		}
		stat := fi.Sys().(*syscall.Stat_t)
		cur := time.Unix(int64(stat.Ctim.Sec), int64(stat.Ctim.Nsec))
		if cur.After(lastTime) {
			lastTime = time.Unix(int64(stat.Ctim.Sec), int64(stat.Ctim.Nsec))
		}

		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return lastTime, nil
}

func PathIsNewer(source string, compare string) bool {
	wwlog.Debug("Comparing times on paths: '%s' - '%s'", source, compare)

	time1, err := DirModTime(source)
	if err != nil {
		wwlog.DebugExc(err, "")
		return false
	}

	time2, err := DirModTime(compare)
	if err != nil {
		wwlog.DebugExc(err, "")
		return false
	}

	return time1.Before(time2)
}

/*
Checks if given string is in slice. I yes returns true, false otherwise.
*/
func InSlice(slice []string, match string) bool {
	for _, val := range slice {
		if val == match {
			return true
		}
	}
	return false
}

func IsDir(path string) bool {
	wwlog.Debug("Checking if path exists as a directory: %s", path)

	if path == "" {
		return false
	}
	if stat, err := os.Stat(path); err == nil && stat.IsDir() {
		return true
	}
	return false
}

func IsFile(path string) bool {
	wwlog.Debug("Checking if path exists as a file: %s", path)

	if path == "" {
		return false
	}

	if stat, err := os.Lstat(path); err == nil && !stat.IsDir() {
		return true
	}
	return false
}

func ReadFile(path string) ([]string, error) {
	lines := []string{}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	_ = f.Close()
	return lines, nil
}

func ValidString(pattern string, s string) bool {
	if b, _ := regexp.MatchString(pattern, s); b {
		return true
	}
	return false
}

func FindFiles(path string) []string {
	var ret []string

	wwlog.Debug("Finding files in path: %s", path)

	err := filepath.Walk(path, func(location string, info os.FileInfo, err error) error {
		if err != nil {
			wwlog.Warn("Error walking path %s: %v", location, err)
			return err
		}

		// Get the relative path from the base directory
		relPath, relErr := filepath.Rel(path, location)
		if relErr != nil {
			wwlog.Warn("Error computing relative path for %s: %v", location, relErr)
			return relErr
		}

		if relPath == "." {
			return nil
		}

		if info.IsDir() {
			wwlog.Debug("FindFiles() found directory: %s", relPath)
			ret = append(ret, relPath+"/")
		} else {
			wwlog.Debug("FindFiles() found file: %s", relPath)
			ret = append(ret, relPath)
		}

		return nil
	})
	if err != nil {
		wwlog.Warn("Error during file walk: %v", err)
		return ret
	}

	return ret
}

/*
Finds all files under a given directory with tar like include and ignore patterns.
/foo/*
will match /foo/baar/ and /foo/baar/sibling
*/
func FindFilterFiles(
	path string,
	includePattern []string,
	ignorePattern []string,
	ignore_xdev bool,
) (ofiles []string, err error) {
	wwlog.Debug("Finding files: %s include: %s ignore: %s", path, includePattern, ignorePattern)

	// Preprocess patterns to remove leading (and trailing) /, as we are handling relative paths
	for i, pattern := range ignorePattern {
		ignorePattern[i] = strings.Trim(pattern, "/")
	}

	// Convert the base path to an absolute path
	absPath, err := filepath.Abs(path)
	if err != nil {
		return ofiles, fmt.Errorf("failed to resolve absolute path: %s: %w", path, err)
	}

	// Expand the include list
	var globedInclude []string
	for _, include := range includePattern {
		globed, err := filepath.Glob(filepath.Join(absPath, include))
		if err != nil {
			return ofiles, fmt.Errorf("failed to glob pattern %s: %w", include, err)
		}
		globedInclude = append(globedInclude, globed...)
	}

	var dev uint64
	if ignore_xdev {
		wwlog.Debug("Ignoring cross-device (xdev) files")
		pathStat, err := os.Stat(absPath)
		if err != nil {
			return ofiles, fmt.Errorf("failed to stat base path: %s: %w", absPath, err)
		}
		dev = pathStat.Sys().(*syscall.Stat_t).Dev
	}

	for _, inc := range globedInclude {
		wwlog.Debug("Processing include pattern: %s", inc)
		stat, err := os.Lstat(inc)
		if err != nil {
			return ofiles, fmt.Errorf("failed to stat include: %s: %w", inc, err)
		}

		if stat.IsDir() {
			// Walk the directory
			err = filepath.WalkDir(inc, func(location string, info fs.DirEntry, err error) error {
				if err != nil {
					return err
				}

				relPath, relErr := filepath.Rel(absPath, location)
				if relErr != nil {
					wwlog.Warn("Error computing relative path for %s: %v", location, relErr)
					return relErr
				}

				if relPath == "." {
					return nil
				}

				fsInfo, err := info.Info()
				if err != nil {
					return err
				}

				if ignore_xdev && fsInfo.Sys().(*syscall.Stat_t).Dev != dev {
					wwlog.Debug("Ignored (cross-device): %s", location)
					return nil
				}

				for _, ignoredPattern := range ignorePattern {
					if ignored, _ := filepath.Match(ignoredPattern, relPath); ignored {
						wwlog.Debug("Ignored %s due to pattern %s", relPath, ignoredPattern)
						if info.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
				}

				ofiles = append(ofiles, relPath)
				return nil
			})
			if err != nil {
				return ofiles, fmt.Errorf("error walking directory %s: %w", inc, err)
			}
		} else {
			// Add the file directly
			relPath, relErr := filepath.Rel(absPath, inc)
			if relErr != nil {
				wwlog.Warn("Error computing relative path for %s: %v", inc, relErr)
				return ofiles, relErr
			}
			ofiles = append(ofiles, relPath)
		}
	}

	return ofiles, nil
}

// ******************************************************************************
func ExecInteractive(command string, a ...string) error {
	wwlog.Debug("ExecInteractive(%s, %s)", command, a)
	c := exec.Command(command, a...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	err := c.Run()
	return err
}

func SystemdStart(systemdName string) error {
	startCmd := fmt.Sprintf("systemctl restart %s", systemdName)
	enableCmd := fmt.Sprintf("systemctl enable %s", systemdName)

	wwlog.Debug("Setting up Systemd service: %s", systemdName)
	err := ExecInteractive("/bin/sh", "-c", startCmd)
	if err != nil {
		return fmt.Errorf("failed to run start cmd: %w", err)
	}
	err = ExecInteractive("/bin/sh", "-c", enableCmd)
	if err != nil {
		return fmt.Errorf("failed to run enable cmd: %w", err)
	}

	return nil
}

func CopyUIDGID(source string, dest string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}

	// root is always good, if we failt to get UID/GID of a file
	var UID = 0
	var GID = 0
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		UID = int(stat.Uid)
		GID = int(stat.Gid)
	}
	wwlog.Debug("Chown %d:%d '%s'", UID, GID, dest)
	err = os.Chown(dest, UID, GID)
	return err
}

func IncrementIPv4(start net.IP, inc uint) net.IP {
	ipv4 := start.To4()
	v4_int := uint(ipv4[0])<<24 + uint(ipv4[1])<<16 + uint(ipv4[2])<<8 + uint(ipv4[3])
	v4_int += inc
	v4_o3 := byte(v4_int & 0xFF)
	v4_o2 := byte((v4_int >> 8) & 0xFF)
	v4_o1 := byte((v4_int >> 16) & 0xFF)
	v4_o0 := byte((v4_int >> 24) & 0xFF)
	ipv4_new := net.IPv4(v4_o0, v4_o1, v4_o2, v4_o3)
	return ipv4_new
}

/*
Appending the lines to the given file
*/
func AppendLines(fileName string, lines []string) (err error) {
	wwlog.Verbose("appending %v lines to %s", len(lines), fileName)
	file, err := os.OpenFile(fileName, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("can't open file: %s: %w", fileName, err)
	}
	defer func() {
		if cerr := file.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	for _, line := range lines {
		wwlog.Debug("Appending '%s' to %s", line, fileName)
		if _, err := fmt.Fprintf(file, "%s\n", line); err != nil {
			return fmt.Errorf("can't write to file: %s: %w", fileName, err)
		}

	}
	return nil
}

var (
	cpioRenumberInodesOnce   sync.Once
	cpioRenumberInodesCached bool
)

// cpioRenumberInodesSupported returns true if the installed cpio supports
// --renumber-inodes (GNU cpio >= 2.13). Result is cached after the first call.
func cpioRenumberInodesSupported() bool {
	cpioRenumberInodesOnce.Do(func() {
		out, _ := exec.Command("cpio", "--help").CombinedOutput()
		cpioRenumberInodesCached = strings.Contains(string(out), "--renumber-inodes")
	})
	return cpioRenumberInodesCached
}

/*
******************************************************************************

	Create an archive using cpio
*/
func CpioCreate(
	rootdir string,
	ifiles []string,
	ofile string,
	format string,
	cpio_args ...string,
) (err error) {
	args := []string{
		"--quiet",
		"--create",
		"--directory", rootdir,
		"--format", format,
		"--file=" + ofile,
	}

	if cpioRenumberInodesSupported() {
		args = append(args, "--renumber-inodes")
	}

	args = append(args, cpio_args...)

	proc := exec.Command("cpio", args...)

	stdin, err := proc.StdinPipe()
	if err != nil {
		return err
	}

	err_in := make(chan error, 1)
	go func() {
		defer func() { _ = stdin.Close() }()
		_, err := io.WriteString(stdin, strings.Join(ifiles, "\n"))
		err_in <- err
	}()

	out, err := proc.CombinedOutput()
	if err != nil {
		wwlog.Error("cpio failed: %s", out)
	} else if len(out) > 0 {
		wwlog.Debug("cpio: %s", out)
	}

	return FirstError(err, <-err_in)
}

/*
******************************************************************************

	compressAtomic compresses src into dst by running `compressor args... src`
	with the compressed stream on stdout, captured to a unique temporary file
	in dst's directory, which is renamed onto dst only after the compressor
	has exited successfully.

	Two properties here are load-bearing on a Warewulf controller, where the
	same image can be built by more than one process at a time — the wwctl CLI
	(`wwctl overlay build`) and warewulfd's on-demand rebuild, triggered
	whenever a node's wwclient polls a stale overlay:

	 1. Nothing is ever written to dst itself, so concurrent builders cannot
	    collide on the output path. Writing to dst directly meant the second
	    builder found the file already present; gzip then asks whether to
	    overwrite, and with stdin closed (as under systemd or a CI runner)
	    it declines and exits 2, failing the whole overlay build.
	 2. The rename is atomic, so warewulfd can never serve a partially written
	    image to a node that happens to PXE boot mid-rebuild. Readers see
	    either the previous complete image or the new one, never a splice.

	Using --stdout also means the source file is never touched, so no --keep
	flag (and no fallback for gzip builds that lack it) is needed.
*/
func compressAtomic(src, dst, compressor string, args ...string) (err error) {
	tmp, err := os.CreateTemp(path.Dir(dst), path.Base(dst)+".tmp-*")
	if err != nil {
		return fmt.Errorf("could not create temporary file for %s: %w", dst, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()

	proc := exec.Command(compressor, append(args, src)...)
	proc.Stdout = tmp
	var stderr bytes.Buffer
	proc.Stderr = &stderr

	runErr := proc.Run()
	if closeErr := tmp.Close(); closeErr != nil && runErr == nil {
		runErr = closeErr
	}
	if runErr != nil {
		err = fmt.Errorf("%s failed to compress %s: %w: %s",
			compressor, src, runErr, strings.TrimSpace(stderr.String()))
		return err
	}
	if stderr.Len() > 0 {
		wwlog.Debug("%s: %s", compressor, strings.TrimSpace(stderr.String()))
	}

	// CreateTemp makes the file 0600; the provisioned images are served by
	// warewulfd and must stay world-readable like the rest of the store.
	if err = os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("could not set mode on %s: %w", tmpName, err)
	}

	if err = os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("could not move compressed image into place: %s: %w", dst, err)
	}

	wwlog.Verbose("Successfully compressed image file: %s", dst)
	return nil
}

/*
******************************************************************************

	Compress a file using zstd. Output is file+".zst" (kept alongside source).
*/
func FileZstd(
	file string,
) (err error) {
	compressor, err := exec.LookPath("zstd")
	if err != nil {
		return fmt.Errorf("zstd is not installed but image compression is configured for zstd; install the zstd package on the warewulf server: %w", err)
	}

	wwlog.Verbose("Using compressor program: %s", compressor)

	// -T0 uses all available cores. Level 3 is the default and gives a good
	// speed/ratio tradeoff; explicit here so behavior doesn't drift across
	// zstd releases.
	return compressAtomic(file, file+".zst", compressor,
		"-T0", "-3", "--quiet", "--stdout")
}

/*
******************************************************************************

	CompressImage compresses `file` using the named algorithm ("gzip" or
	"zstd"). It returns the suffix that was appended (".gz" or ".zst") so
	callers can construct the resulting file path. Unknown formats fall back
	to gzip for backward compatibility.
*/
func CompressImage(file, format string) (suffix string, err error) {
	switch format {
	case "zstd":
		return ".zst", FileZstd(file)
	case "gzip", "":
		return ".gz", FileGz(file)
	default:
		wwlog.Warn("unknown image compression %q; falling back to gzip", format)
		return ".gz", FileGz(file)
	}
}

/*
******************************************************************************

	Compress a file using gzip or pigz
*/
func FileGz(
	file string,
) (err error) {
	file_gz := file + ".gz"

	compressor, err := exec.LookPath("pigz")
	if err != nil {
		wwlog.Verbose("Could not locate PIGZ")
		compressor, err = exec.LookPath("gzip")
		if err != nil {
			wwlog.Verbose("Could not locate GZIP")
			return fmt.Errorf("no compressor program for image file: %s: %w", file_gz, err)
		}
	}

	wwlog.Verbose("Using compressor program: %s", compressor)

	// --stdout is understood by every gzip and pigz release, which is why no
	// --keep fallback is needed here any more: the source file is left alone
	// because we never ask the compressor to replace it.
	return compressAtomic(file, file_gz, compressor, "--stdout")
}

/*
******************************************************************************

	Create an archive using cpio (gzip-compressed). Equivalent to
	BuildFsImageCompress with compression="gzip", kept as a stable signature
	for callers that don't need to pick a compression algorithm (e.g. overlay
	images, which remain gzip-only at the time of writing).
*/
func BuildFsImage(
	name string,
	rootfsPath string,
	imagePath string,
	include []string,
	ignore []string,
	ignore_xdev bool,
	format string,
	cpio_args ...string,
) (err error) {
	return BuildFsImageCompress(name, rootfsPath, imagePath, include, ignore, ignore_xdev, "gzip", format, cpio_args...)
}

/*
******************************************************************************

	Create an archive using cpio and compress the result with the named
	algorithm ("gzip" or "zstd"). The compressed file is written next to
	`imagePath` with a `.gz` or `.zst` suffix.
*/
func BuildFsImageCompress(
	name string,
	rootfsPath string,
	imagePath string,
	include []string,
	ignore []string,
	ignore_xdev bool,
	compression string,
	format string,
	cpio_args ...string,
) (err error) {
	err = os.MkdirAll(path.Dir(imagePath), 0o755)
	if err != nil {
		return fmt.Errorf("failed to create image directory for %s: %s: %w", name, imagePath, err)
	}
	wwlog.Debug("Created image directory for %s: %s", name, imagePath)

	files, err := FindFilterFiles(
		rootfsPath,
		include,
		ignore,
		ignore_xdev)
	if err != nil {
		return fmt.Errorf("failed discovering files for %s: %s: %w", name, rootfsPath, err)
	}

	// The cpio archive is staged under a unique name rather than at imagePath
	// itself. imagePath is a fixed, shared location (e.g. the provision store's
	// .../n0004/__SYSTEM__.img), and more than one builder can be working on it
	// at once — the wwctl CLI and warewulfd's on-demand rebuild. Sharing the
	// staging path meant whichever builder finished first deleted the archive
	// out from under the other's compressor. Staging privately means concurrent
	// builders are independent all the way to the final rename.
	stage, err := os.CreateTemp(path.Dir(imagePath), path.Base(imagePath)+".stage-*")
	if err != nil {
		return fmt.Errorf("failed to create staging file for %s: %s: %w", name, imagePath, err)
	}
	stagePath := stage.Name()
	_ = stage.Close()
	defer func() {
		if rerr := os.Remove(stagePath); rerr != nil && !os.IsNotExist(rerr) {
			wwlog.Warn("could not remove staged image for %s: %s: %s", name, stagePath, rerr)
		}
	}()

	err = CpioCreate(
		rootfsPath,
		files,
		stagePath,
		format,
		cpio_args...)
	if err != nil {
		return fmt.Errorf("failed creating image for %s: %s: %w", name, imagePath, err)
	}

	wwlog.Info("Created image for %s: %s", name, imagePath)

	suffix, err := CompressImage(stagePath, compression)
	if err != nil {
		return fmt.Errorf("failed to compress image for %s: %s: %w", name, imagePath+suffix, err)
	}

	// Both the compressor's output and the final destination live in the same
	// directory, so this rename is atomic: warewulfd serves either the previous
	// complete image or the new one, never a partially written file.
	if err := os.Rename(stagePath+suffix, imagePath+suffix); err != nil {
		_ = os.Remove(stagePath + suffix)
		return fmt.Errorf("failed to publish image for %s: %s: %w", name, imagePath+suffix, err)
	}

	wwlog.Info("Compressed image for %s: %s", name, imagePath+suffix)

	// Only the compressed file is served for provisioning; the uncompressed cpio
	// archive was just the compressor's input, and the deferred cleanup above
	// removes it. Any uncompressed image left at imagePath by an older Warewulf
	// is stale from this point on, so drop it rather than serving it later.
	if IsFile(imagePath) {
		if err := os.Remove(imagePath); err != nil {
			wwlog.Warn("could not remove uncompressed image for %s: %s: %s", name, imagePath, err)
		}
	}

	return nil
}

/*
Get size of given directory in bytes
*/
func DirSize(path string) (int64, error) {
	var size int64
	err := filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return err
	})
	return size, err
}

/*
Convert bytes to human friendly format
*/
func ByteToString(b int64) string {
	const base = 1024
	if b < base {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(base), 0
	for n := b / base; n >= base; n /= base {
		div *= base
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func HashFile(file *os.File) (string, error) {
	if prevOffset, err := file.Seek(0, 0); err != nil {
		return "", err
	} else {
		hasher := sha256.New()
		if _, err := io.Copy(hasher, file); err != nil {
			return "", err
		}
		if _, err := file.Seek(prevOffset, 0); err != nil {
			return "", err
		}
		return hex.EncodeToString(hasher.Sum(nil)), nil
	}
}

func EncodeYaml(data interface{}) ([]byte, error) {
	buf := new(bytes.Buffer)
	encoder := yaml.NewEncoder(buf)
	encoder.SetIndent(2)
	err := encoder.Encode(data)
	return buf.Bytes(), err
}

func EqualYaml(a interface{}, b interface{}) (bool, error) {
	aYaml, err := EncodeYaml(a)
	if err != nil {
		return false, err
	}

	bYaml, err := EncodeYaml(b)
	if err != nil {
		return false, err
	}

	return bytes.Equal(aYaml, bYaml), nil
}

// BoolP returns the value of a bool pointer, or false if nil
func BoolP(p *bool) bool {
	return p != nil && *p
}

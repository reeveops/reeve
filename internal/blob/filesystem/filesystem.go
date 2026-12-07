package filesystem

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/reeveops/reeve/internal/blob"
)

// Store is the filesystem:// blob adapter. Atomic writes via tmpfile +
// rename, conditional writes via hashing the existing contents. Used for
// local testing and `reeve run preview --local`.
//
// Containment: every operation resolves its key through an *os.Root opened
// on the bucket directory, so the kernel refuses any path that leaves it.
// This replaces a hand-rolled string check that inspected the key for "/.."
// and friends. The string check could not see symlinks: a symlinked
// subdirectory under the bucket passed it and then wrote wherever the link
// pointed. os.Root resolves each component against the root descriptor and
// rejects the traversal instead.
type Store struct {
	root string
}

// New returns a Store rooted at dir. dir is created if missing.
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// Fail here rather than on first use if the bucket path is unusable.
	r, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	_ = r.Close()
	return &Store{root: abs}, nil
}

// openRoot opens a root handle for one operation. Opening per call rather
// than holding one for the Store's lifetime keeps the descriptor count flat
// (tests build many Stores) and costs a single openat.
func (s *Store) openRoot() (*os.Root, error) { return os.OpenRoot(s.root) }

// cleanKey normalizes a blob key to a slash-separated path relative to the
// root and rejects lexical escapes.
//
// This is no longer the security boundary - os.Root is - but it is kept
// because it catches the common mistake with a message that names the
// problem ("escapes root") instead of surfacing a syscall-level error, and
// because it normalizes "a/../b" before it reaches the filesystem. The
// escapes it cannot see (symlinks) are exactly the ones os.Root stops.
func cleanKey(key string) (string, error) {
	k := filepath.ToSlash(key)
	if strings.TrimSpace(k) == "" {
		return "", errors.New("blob key is empty")
	}
	if strings.HasPrefix(k, "/") {
		return "", errors.New("blob key escapes root: must be relative to the bucket")
	}
	k = path.Clean(k)
	if k == ".." || strings.HasPrefix(k, "../") {
		return "", errors.New("blob key escapes root")
	}
	if k == "." {
		return "", errors.New("blob key is empty")
	}
	// Internal namespaces never contain objects. Refusing them here lets
	// List skip those subtrees without hiding a real key.
	if isInternalKey(k) {
		return "", fmt.Errorf("blob key %q is inside a reserved internal namespace", key)
	}
	return k, nil
}

// osKey converts a cleaned key to the platform path os.Root expects.
func osKey(k string) string { return filepath.FromSlash(k) }

func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, *blob.Metadata, error) {
	k, err := cleanKey(key)
	if err != nil {
		return nil, nil, err
	}
	r, err := s.openRoot()
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()

	// Hold the shard lock in shared mode so the body and version come from one
	// generation. Readers overlap with each other and wait only for writers.
	lock, err := acquireShardReadLock(ctx, r, k)
	if err != nil {
		return nil, nil, err
	}
	defer lock.release()

	f, err := r.Open(osKey(k))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, blob.ErrNotFound
		}
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	etag, err := versionForInfo(r, k, st)
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	// f outlives the root handle and the lock release deliberately: an
	// *os.File stays valid after the directory descriptor it was opened from
	// is closed, and the bytes behind the handle no longer change once this
	// read pinned the object's version.
	return f, &blob.Metadata{ETag: etag, LastModified: st.ModTime().Unix(), Size: st.Size()}, nil
}

func (s *Store) Put(ctx context.Context, key string, r io.Reader) (*blob.Metadata, error) {
	k, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lock, err := acquireShardLock(root, k)
	if err != nil {
		return nil, err
	}
	defer lock.release()
	return writeAtomic(root, k, r)
}

func (s *Store) PutIfMatch(ctx context.Context, key string, r io.Reader, ifMatch string) (*blob.Metadata, error) {
	k, err := cleanKey(key)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()

	// Lock state keys retain the legacy per-key lock for compatibility with
	// running versions that predate sharding. High-churn namespaces use only
	// the bounded shard set.
	if strings.HasPrefix(k, "locks/") {
		legacyLock, err := acquireLegacyLock(root, k)
		if err != nil {
			return nil, err
		}
		defer legacyLock.release()
	}
	lock, err := acquireShardLock(root, k)
	if err != nil {
		return nil, err
	}
	defer lock.release()

	current, _, statErr := inspectKey(root, k)
	// Only "not there" may be read as absence. Any other stat/read failure
	// (a permissions problem, a truncated read) previously fell through the
	// ifMatch=="" branch and CREATED the object, overwriting whatever was
	// really there - a fail-open on the create-if-absent path.
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("read current object %q: %w", key, statErr)
	}
	if ifMatch == "" {
		if statErr == nil {
			return nil, blob.ErrPreconditionFailed // exists, but we required absence
		}
	} else if current != ifMatch {
		return nil, blob.ErrPreconditionFailed
	}

	return writeAtomic(root, k, r)
}

func (s *Store) Delete(ctx context.Context, key string) error {
	k, err := cleanKey(key)
	if err != nil {
		return err
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := acquireShardLock(root, k)
	if err != nil {
		return err
	}
	defer lock.release()
	if err := root.Remove(osKey(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return removeGeneration(root, k)
}

func (s *Store) List(ctx context.Context, prefix string) ([]string, error) {
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fsys := root.FS()

	// An empty prefix lists the whole bucket; io/fs spells that ".".
	start := "."
	if strings.TrimSpace(prefix) != "" {
		k, err := cleanKey(prefix)
		if err != nil {
			return nil, err
		}
		start = path.Clean(k)
	}

	info, err := fs.Stat(fsys, start)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		// Treat as a single-key match.
		return []string{start}, nil
	}

	var out []string
	err = fs.WalkDir(fsys, start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if isInternalKey(p) {
				return fs.SkipDir
			}
			return nil
		}
		if isInternalKey(p) {
			return nil
		}
		// WalkDir yields slash paths already relative to the bucket root,
		// which is exactly the key form callers expect back.
		out = append(out, p)
		return nil
	})
	return out, err
}

// ListMetadata returns object metadata with a persisted write generation as
// the version. It does not read object content.
func (s *Store) ListMetadata(ctx context.Context, prefix string) ([]blob.ListedObject, error) {
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fsys := root.FS()

	start := "."
	if strings.TrimSpace(prefix) != "" {
		k, err := cleanKey(prefix)
		if err != nil {
			return nil, err
		}
		start = path.Clean(k)
	}

	info, err := fs.Stat(fsys, start)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		var out []blob.ListedObject
		if err := appendListedObject(root, start, &out); err != nil {
			return nil, err
		}
		return out, nil
	}

	var out []blob.ListedObject
	err = fs.WalkDir(fsys, start, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if isInternalKey(p) {
				return fs.SkipDir
			}
			return nil
		}
		if isInternalKey(p) {
			return nil
		}
		return appendListedObject(root, p, &out)
	})
	return out, err
}

// DeleteIfMatch removes key only while it is still the listed version.
func (s *Store) DeleteIfMatch(ctx context.Context, key, version string) error {
	if version == "" {
		return blob.ErrPreconditionFailed
	}
	k, err := cleanKey(key)
	if err != nil {
		return err
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := acquireShardLock(root, k)
	if err != nil {
		return err
	}
	defer lock.release()

	current, _, err := inspectKey(root, k)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
		return blob.ErrNotFound
	}
	if err != nil {
		return err
	}
	if current != version {
		return blob.ErrPreconditionFailed
	}
	if err := root.Remove(osKey(k)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return blob.ErrNotFound
		}
		return err
	}
	return removeGeneration(root, k)
}

func listedObject(root *os.Root, key string) (blob.ListedObject, error) {
	lock, err := acquireShardLock(root, key)
	if err != nil {
		return blob.ListedObject{}, err
	}
	defer lock.release()

	version, info, err := inspectKey(root, key)
	if err != nil {
		return blob.ListedObject{}, err
	}
	return blob.ListedObject{
		Key:          key,
		Version:      version,
		LastModified: info.ModTime().Unix(),
		Size:         info.Size(),
	}, nil
}

func appendListedObject(root *os.Root, key string, out *[]blob.ListedObject) error {
	listed, err := listedObject(root, key)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	*out = append(*out, listed)
	return nil
}

// writeAtomic writes r to key via a sibling temp file plus rename. Both the
// temp and the target are resolved through root, so neither can land outside
// the bucket.
func writeAtomic(root *os.Root, key string, r io.Reader) (*blob.Metadata, error) {
	dir := path.Dir(key)
	if dir != "." {
		if err := root.MkdirAll(osKey(dir), 0o750); err != nil {
			return nil, err
		}
	}

	tmpKey, tmp, err := createTemp(root, dir)
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = root.Remove(osKey(tmpKey)) }

	n, err := io.Copy(tmp, r)
	if err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, err
	}
	generation, err := newGeneration()
	if err != nil {
		cleanup()
		return nil, err
	}
	// Publish the generation before the object. A failure between these
	// renames may invalidate an old version, but can never let it delete a
	// replacement.
	if err := writeGeneration(root, key, generation); err != nil {
		cleanup()
		return nil, err
	}
	if err := root.Rename(osKey(tmpKey), osKey(key)); err != nil {
		cleanup()
		return nil, err
	}
	return &blob.Metadata{ETag: generationVersion(generation), Size: n}, nil
}

// createTemp makes an exclusive temp file beside the target. os.Root has no
// CreateTemp, so this is the same retry-on-collision loop with O_EXCL.
func createTemp(root *os.Root, dir string) (string, *os.File, error) {
	var lastErr error
	for i := 0; i < 10; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", nil, err
		}
		name := ".reeve-tmp-" + hex.EncodeToString(b[:])
		key := name
		if dir != "." {
			key = dir + "/" + name
		}
		f, err := root.OpenFile(osKey(key), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return key, f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
		lastErr = err
	}
	return "", nil, lastErr
}

// --- helpers ---

func inspectKey(root *os.Root, key string) (string, fs.FileInfo, error) {
	info, err := root.Stat(osKey(key))
	if err != nil {
		return "", nil, err
	}
	version, err := versionForInfo(root, key, info)
	return version, info, err
}

func versionForInfo(root *os.Root, key string, info fs.FileInfo) (string, error) {
	generation, err := readGeneration(root, key)
	if err != nil {
		return "", err
	}
	if generation != "" {
		return generationVersion(generation), nil
	}
	return legacyVersion(info), nil
}

func generationVersion(generation string) string { return "generation:" + generation }

func legacyVersion(info fs.FileInfo) string {
	// Objects created before generation tracking use metadata until their next
	// write. Every write through this Store creates a generation.
	return fmt.Sprintf("legacy:%d:%d", info.Size(), info.ModTime().UnixNano())
}

const generationNamespace = ".reeve-generations"

func generationPathFor(key string) string {
	sum := sha256.Sum256([]byte(key))
	return generationNamespace + "/" + hex.EncodeToString(sum[:])
}

func newGeneration() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func readGeneration(root *os.Root, key string) (string, error) {
	f, err := root.Open(osKey(generationPathFor(key)))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	value, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil {
		return "", err
	}
	if len(value) != 32 {
		return "", fmt.Errorf("invalid generation for object %q", key)
	}
	return string(value), nil
}

func writeGeneration(root *os.Root, key, generation string) error {
	if err := root.MkdirAll(osKey(generationNamespace), 0o750); err != nil {
		return err
	}
	tmpKey, tmp, err := createTemp(root, generationNamespace)
	if err != nil {
		return err
	}
	cleanup := func() { _ = root.Remove(osKey(tmpKey)) }
	if _, err := io.WriteString(tmp, generation); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := root.Rename(osKey(tmpKey), osKey(generationPathFor(key))); err != nil {
		cleanup()
		return err
	}
	return nil
}

func removeGeneration(root *os.Root, key string) error {
	err := root.Remove(osKey(generationPathFor(key)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func isInternalKey(key string) bool {
	if isTemporaryKey(key) {
		return true
	}
	for _, namespace := range []string{lockNamespace, generationNamespace} {
		if key == namespace || strings.HasPrefix(key, namespace+"/") {
			return true
		}
	}
	return false
}

const temporaryPrefix = ".reeve-tmp-"

func isTemporaryKey(key string) bool {
	for _, part := range strings.Split(key, "/") {
		if strings.HasPrefix(part, temporaryPrefix) {
			return true
		}
	}
	return false
}

type fileLock struct {
	root *os.Root
	key  string
	f    *os.File
}

// release drops the flock. It deliberately does NOT unlink the lockfile.
//
// Unlinking races: with A holding the lock and B already blocked in
// Flock on the same inode, A's unlink lets B proceed on a now-unlinked
// inode while C opens the path fresh, creates a NEW inode and locks that.
// B and C then both believe they hold the lock and their operations
// interleave. Keeping each shard inode in place makes every waiter contend
// on the same bounded set of files.
func (l *fileLock) release() {
	if l.f != nil {
		_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
		_ = l.f.Close()
	}
}

// lockNamespace is a reserved directory holding lockfiles. It is NOT part
// of the object key space: cleanKey refuses keys inside it and List skips
// it, so a lockfile can never collide with, hide, or be mistaken for an
// object.
//
// Locks used to sit beside their target as "<key>.lock", which put them in
// the key space. Sharded locks bound storage for high-churn objects, while
// PutIfMatch retains legacy per-key locks only under locks/ for upgrade
// compatibility with the lock state machine.
const lockNamespace = ".reeve-locks"

const lockShardCount = 256

func lockPathFor(key string) string {
	sum := sha256.Sum256([]byte(key))
	return lockNamespace + "/" + hex.EncodeToString(sum[:])
}

func shardLockPathFor(key string) string {
	sum := sha256.Sum256([]byte(key))
	shard := int(sum[0]) % lockShardCount
	return fmt.Sprintf("%s/shard-%03d", lockNamespace, shard)
}

func acquireLegacyLock(root *os.Root, key string) (*fileLock, error) {
	return acquireLockPath(root, lockPathFor(key))
}

func acquireShardLock(root *os.Root, key string) (*fileLock, error) {
	return acquireLockPath(root, shardLockPathFor(key))
}

// acquireShardReadLock takes the shard lock in shared mode. It polls so a
// stuck writer cannot hold the read past ctx cancellation.
func acquireShardReadLock(ctx context.Context, root *os.Root, key string) (*fileLock, error) {
	lockKey := shardLockPathFor(key)
	f, err := openLockFile(root, lockKey)
	if err != nil {
		return nil, err
	}
	const poll = 5 * time.Millisecond
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			return &fileLock{root: root, key: lockKey, f: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

func acquireLockPath(root *os.Root, lockKey string) (*fileLock, error) {
	f, err := openLockFile(root, lockKey)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &fileLock{root: root, key: lockKey, f: f}, nil
}

func openLockFile(root *os.Root, lockKey string) (*os.File, error) {
	if err := root.MkdirAll(osKey(lockNamespace), 0o750); err != nil {
		return nil, err
	}
	// Concurrent O_CREATE opens of the same path spuriously return ENOENT
	// on macOS even with the parent directory in place. Retry: the racing
	// winner's create makes the next attempt succeed immediately.
	var f *os.File
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		f, err = root.OpenFile(osKey(lockKey), os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	return f, err
}

// compile-time check
var _ blob.Store = (*Store)(nil)

// ReadBytes is a convenience wrapper that reads a key into a byte slice.
func ReadBytes(ctx context.Context, s blob.Store, key string) ([]byte, *blob.Metadata, error) {
	rc, md, err := s.Get(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, rc); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), md, nil
}

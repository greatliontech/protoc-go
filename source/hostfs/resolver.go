package hostfs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/source"
)

// Mapping associates an optional canonical forward-slash virtual prefix with a
// host directory or file path (`-I<disk_dir>` when VirtualPrefix is empty, or
// `-I<virtual_prefix>=<disk_path>` when VirtualPrefix is non-empty).
type Mapping struct {
	VirtualPrefix string
	DiskPath      string
}

// Options configures symlink confinement on a hostfs Resolver. Its zero value
// equals DefaultOptions() (`AllowExternalSymlinks: false`, confining all
// directory opens via os.OpenRoot).
type Options struct {
	// AllowExternalSymlinks permits symbolic links inside a configured include
	// directory to resolve outside that directory root when true. When false
	// (the default), os.OpenRoot enforces kernel-confined directory traversal.
	AllowExternalSymlinks bool
}

// DefaultOptions returns standard hostfs Options (`AllowExternalSymlinks: false`).
func DefaultOptions() Options {
	return Options{}
}

// ParseFlag parses a `-I` / `--proto_path` CLI flag value (`<disk_dir>` or
// `<virtual_prefix>=<disk_path>`) into a validated Mapping.
func ParseFlag(spec string) (Mapping, error) {
	if spec == "" {
		return Mapping{}, fmt.Errorf("%w: empty include flag", ErrInvalidConfig)
	}
	if strings.IndexByte(spec, 0) >= 0 {
		return Mapping{}, fmt.Errorf("%w: include flag must not contain NUL bytes", ErrInvalidConfig)
	}
	if eq := strings.IndexByte(spec, '='); eq >= 0 {
		vpref := spec[:eq]
		disk := spec[eq+1:]
		if vpref != "" {
			if err := source.ValidatePath(vpref); err != nil {
				return Mapping{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
			}
		}
		if disk == "" {
			return Mapping{}, fmt.Errorf("%w: empty disk path in %q", ErrInvalidConfig, spec)
		}
		return Mapping{VirtualPrefix: vpref, DiskPath: disk}, nil
	}
	return Mapping{DiskPath: spec}, nil
}

// Resolver resolves canonical forward-slash virtual .proto paths against an
// ordered list of host filesystem include roots and prefix mappings.
type Resolver struct {
	opts     Options
	mappings []Mapping
}

// New constructs a symlink-confined *Resolver searching roots in precedence order.
func New(roots ...string) (*Resolver, error) {
	mappings := make([]Mapping, len(roots))
	for i, r := range roots {
		mappings[i] = Mapping{DiskPath: r}
	}
	return NewMappings(DefaultOptions(), mappings...)
}

// NewMappings constructs a *Resolver with explicit Options and ordered Mappings.
func NewMappings(opts Options, mappings ...Mapping) (*Resolver, error) {
	cleaned := make([]Mapping, len(mappings))
	for i, m := range mappings {
		if m.VirtualPrefix != "" {
			if err := source.ValidatePath(m.VirtualPrefix); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
			}
		}
		if m.DiskPath == "" || strings.IndexByte(m.DiskPath, 0) >= 0 {
			return nil, fmt.Errorf("%w: invalid disk path %q", ErrInvalidConfig, m.DiskPath)
		}
		cleaned[i] = Mapping{
			VirtualPrefix: m.VirtualPrefix,
			DiskPath:      filepath.Clean(m.DiskPath),
		}
	}
	return &Resolver{
		opts:     opts,
		mappings: cleaned,
	}, nil
}

// Mappings returns a defensive copy of r's configured Mappings in precedence order.
func (r *Resolver) Mappings() []Mapping {
	if r == nil {
		return nil
	}
	return slices.Clone(r.mappings)
}

// Open validates virtualPath and reads the first matching regular file across
// r's configured mappings in precedence order.
func (r *Resolver) Open(virtualPath string) ([]byte, error) {
	if err := source.ValidatePath(virtualPath); err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("%w: %s", source.ErrNotFound, virtualPath)
	}
	for _, m := range r.mappings {
		data, found, err := r.readMapping(m, virtualPath)
		if err != nil {
			return nil, err
		}
		if found {
			return data, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", source.ErrNotFound, virtualPath)
}

// ResolveDiskPath returns the cleaned host disk path of the first regular file
// matching virtualPath across r's mappings, or an error wrapping
// source.ErrNotFound / source.ErrInvalidPath.
func (r *Resolver) ResolveDiskPath(virtualPath string) (string, error) {
	if err := source.ValidatePath(virtualPath); err != nil {
		return "", err
	}
	if r == nil {
		return "", fmt.Errorf("%w: %s", source.ErrNotFound, virtualPath)
	}
	for _, m := range r.mappings {
		diskCandidate, _, ok, err := r.probeDiskCandidate(m, virtualPath)
		if err != nil {
			return "", err
		}
		if ok {
			return diskCandidate, nil
		}
	}
	return "", fmt.Errorf("%w: %s", source.ErrNotFound, virtualPath)
}

// ResolveVirtualPath maps a host diskPath back to its canonical virtual .proto
// path under r's configured mappings, returning ErrUnmapped if diskPath is
// outside all mappings (or contains `..` traversal after the mapping root),
// *ShadowedError (wrapping ErrShadowed) if an earlier mapping shadows the
// resolved virtual path, or an error wrapping source.ErrNotFound if diskPath
// does not exist as a readable regular file.
func (r *Resolver) ResolveVirtualPath(diskPath string) (string, error) {
	if diskPath == "" || strings.IndexByte(diskPath, 0) >= 0 {
		return "", fmt.Errorf("%w: invalid disk path %q", ErrInvalidConfig, diskPath)
	}
	if r == nil || len(r.mappings) == 0 {
		return "", fmt.Errorf("%w: %s", ErrUnmapped, diskPath)
	}
	normDisk := normalizePreservingDotDot(diskPath)

	matchedIdx := -1
	var virtualPath string
	for i, m := range r.mappings {
		vp, ok := reverseMapDiskToVirtual(normDisk, m)
		if ok {
			matchedIdx = i
			virtualPath = vp
			break
		}
	}
	if matchedIdx < 0 {
		return "", fmt.Errorf("%w: %s", ErrUnmapped, diskPath)
	}

	// Verify no higher-precedence mapping shadows virtualPath with an existing file.
	for i := range matchedIdx {
		shadowDisk, _, ok, err := r.probeDiskCandidate(r.mappings[i], virtualPath)
		if err != nil {
			return "", err
		}
		if ok {
			return "", &ShadowedError{
				DiskPath:          normDisk,
				VirtualPath:       virtualPath,
				ShadowingDiskPath: shadowDisk,
			}
		}
	}

	// Verify the caller's uncollapsed diskPath exists on the OS as a regular file
	// and refers to the exact same OS file as the confined candidate under m.
	rawInfo, rawErr := os.Stat(diskPath)
	if rawErr != nil {
		if errors.Is(rawErr, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", source.ErrNotFound, normDisk)
		}
		return "", rawErr
	}
	if rawInfo.IsDir() {
		return "", fmt.Errorf("%w: %s", source.ErrNotFound, normDisk)
	}

	_, candInfo, found, err := r.probeDiskCandidate(r.mappings[matchedIdx], virtualPath)
	if err != nil {
		return "", err
	}
	if !found || !os.SameFile(rawInfo, candInfo) {
		return "", fmt.Errorf("%w: %s", ErrUnmapped, diskPath)
	}
	if _, foundRead, rErr := r.readMapping(r.mappings[matchedIdx], virtualPath); rErr != nil {
		return "", rErr
	} else if !foundRead {
		return "", fmt.Errorf("%w: %s", source.ErrNotFound, normDisk)
	}
	return virtualPath, nil
}

type preparedMapping struct {
	mapping      Mapping
	missing      bool
	exactLinkErr error
	info         os.FileInfo
	root         *os.Root
}

// DiscoverProtoFiles walks r's configured mappings in precedence order and
// returns a sorted, deduplicated slice of all visible canonical `.proto`
// virtual paths resolvable through r.
func (r *Resolver) DiscoverProtoFiles() ([]string, error) {
	if r == nil {
		return nil, nil
	}

	pms := make([]preparedMapping, len(r.mappings))
	defer func() {
		for _, pm := range pms {
			if pm.root != nil {
				_ = pm.root.Close()
			}
		}
	}()

	for i, m := range r.mappings {
		pm := preparedMapping{mapping: m}
		if !r.opts.AllowExternalSymlinks && m.VirtualPrefix != "" {
			if linfo, lErr := os.Lstat(m.DiskPath); lErr == nil && linfo.Mode()&fs.ModeSymlink != 0 {
				pm.exactLinkErr = fmt.Errorf("hostfs: symlink %q rejected when AllowExternalSymlinks is false", m.DiskPath)
			}
		}
		info, err := os.Stat(m.DiskPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				pm.missing = true
				pms[i] = pm
				continue
			}
			return nil, err
		}
		pm.info = info
		if info.IsDir() && !r.opts.AllowExternalSymlinks {
			openedRoot, rErr := os.OpenRoot(m.DiskPath)
			if rErr != nil {
				if errors.Is(rErr, fs.ErrNotExist) {
					pm.missing = true
					pms[i] = pm
					continue
				}
				return nil, rErr
			}
			pm.root = openedRoot
		}
		pms[i] = pm
	}

	seen := make(map[string]bool, 32)
	out := make([]string, 0, 32)

	consider := func(srcIdx int, vp string) {
		if !strings.HasSuffix(vp, ".proto") {
			return
		}
		if err := source.ValidatePath(vp); err != nil {
			return
		}
		if seen[vp] {
			return
		}
		seen[vp] = true

		for j := range srcIdx {
			ok, err := r.probePrepared(pms[j], vp)
			if err != nil || ok {
				return
			}
		}
		relSlash, exact, matched := matchVirtualPrefix(vp, pms[srcIdx].mapping.VirtualPrefix)
		if !matched {
			return
		}
		if exact {
			out = append(out, vp)
			return
		}
		if _, lErr := filepath.Localize(relSlash); lErr == nil {
			out = append(out, vp)
		}
	}

	for i, pm := range pms {
		if pm.missing || pm.info == nil {
			continue
		}
		if !pm.info.IsDir() {
			if pm.mapping.VirtualPrefix != "" && pm.exactLinkErr == nil {
				consider(i, pm.mapping.VirtualPrefix)
			}
			continue
		}
		if err := r.walkMappingDir(i, pm.mapping, pm.root, "", pm.mapping.DiskPath, []os.FileInfo{pm.info}, consider); err != nil {
			return nil, err
		}
	}

	slices.Sort(out)
	return out, nil
}

func (r *Resolver) probePrepared(pm preparedMapping, virtualPath string) (bool, error) {
	relSlash, exact, matched := matchVirtualPrefix(virtualPath, pm.mapping.VirtualPrefix)
	if !matched {
		return false, nil
	}
	if exact {
		if pm.exactLinkErr != nil {
			return false, pm.exactLinkErr
		}
		if pm.missing || pm.info == nil || pm.info.IsDir() {
			return false, nil
		}
		return true, nil
	}
	if pm.missing || pm.info == nil || !pm.info.IsDir() {
		return false, nil
	}
	localRel, err := filepath.Localize(relSlash)
	if err != nil {
		return false, nil
	}
	if pm.root != nil {
		info, sErr := pm.root.Stat(localRel)
		if sErr != nil {
			if errors.Is(sErr, fs.ErrNotExist) || isNonDirRootAncestor(pm.root, localRel) {
				return false, nil
			}
			return false, sErr
		}
		return !info.IsDir(), nil
	}
	full := filepath.Join(pm.mapping.DiskPath, localRel)
	info, sErr := os.Stat(full)
	if sErr != nil {
		if errors.Is(sErr, fs.ErrNotExist) || isNonDirOSAncestor(pm.mapping.DiskPath, localRel) {
			return false, nil
		}
		return false, sErr
	}
	return !info.IsDir(), nil
}

func (r *Resolver) walkMappingDir(
	srcIdx int,
	m Mapping,
	root *os.Root,
	relSlashPrefix string,
	diskDir string,
	activeDirs []os.FileInfo,
	consider func(srcIdx int, vp string),
) error {
	entries, err := os.ReadDir(diskDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".git" {
			continue
		}
		isDir := entry.IsDir()
		isSymlink := entry.Type()&fs.ModeSymlink != 0
		if !isDir && !isSymlink && !strings.HasSuffix(name, ".proto") {
			continue
		}
		childRelSlash := name
		if relSlashPrefix != "" {
			childRelSlash = relSlashPrefix + "/" + name
		}

		if isDir {
			subInfo, infoErr := entry.Info()
			if infoErr != nil {
				continue
			}
			if containsSameFile(activeDirs, subInfo) {
				continue
			}
			childDisk := filepath.Join(diskDir, name)
			if err := r.walkMappingDir(srcIdx, m, root, childRelSlash, childDisk, append(activeDirs, subInfo), consider); err != nil {
				return err
			}
			continue
		}

		if isSymlink {
			childDisk := filepath.Join(diskDir, name)
			var targetInfo os.FileInfo
			var statErr error
			if root != nil {
				if localRel, lErr := filepath.Localize(childRelSlash); lErr == nil {
					targetInfo, statErr = root.Stat(localRel)
				} else {
					statErr = lErr
				}
			} else {
				targetInfo, statErr = os.Stat(childDisk)
			}
			if statErr != nil {
				// Escaping or broken symlink cannot supply a file from this mapping;
				// any lower-precedence candidate with the same virtual path will probe
				// pms[srcIdx] first via probePrepared and fail closed if escaping.
				continue
			}
			if targetInfo.IsDir() {
				if containsSameFile(activeDirs, targetInfo) {
					continue
				}
				if err := r.walkMappingDir(srcIdx, m, root, childRelSlash, childDisk, append(activeDirs, targetInfo), consider); err != nil {
					return err
				}
				continue
			}
		}

		consider(srcIdx, joinVirtualPrefix(m.VirtualPrefix, childRelSlash))
	}
	return nil
}

func containsSameFile(haystack []os.FileInfo, needle os.FileInfo) bool {
	for _, fi := range haystack {
		if os.SameFile(fi, needle) {
			return true
		}
	}
	return false
}

func (r *Resolver) readMapping(m Mapping, virtualPath string) ([]byte, bool, error) {
	relSlash, exact, matched := matchVirtualPrefix(virtualPath, m.VirtualPrefix)
	if !matched {
		return nil, false, nil
	}
	if exact {
		return r.readExactMappingFile(m.DiskPath)
	}
	localRel, err := filepath.Localize(relSlash)
	if err != nil {
		return nil, false, nil
	}

	rootInfo, statErr := os.Stat(m.DiskPath)
	if statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("hostfs: stat root %q: %w", m.DiskPath, statErr)
	}
	if !rootInfo.IsDir() {
		return nil, false, nil
	}

	if !r.opts.AllowExternalSymlinks {
		root, rootErr := os.OpenRoot(m.DiskPath)
		if rootErr != nil {
			if errors.Is(rootErr, fs.ErrNotExist) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("hostfs: open root %q: %w", m.DiskPath, rootErr)
		}
		defer root.Close()

		f, openErr := root.Open(localRel)
		if openErr != nil {
			if errors.Is(openErr, fs.ErrNotExist) || isNonDirRootAncestor(root, localRel) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("hostfs: open %q in %q: %w", virtualPath, m.DiskPath, openErr)
		}
		defer f.Close()

		info, infoErr := f.Stat()
		if infoErr != nil {
			return nil, false, fmt.Errorf("hostfs: stat %q in %q: %w", virtualPath, m.DiskPath, infoErr)
		}
		if info.IsDir() {
			return nil, false, nil
		}
		data, readErr := io.ReadAll(f)
		if readErr != nil {
			return nil, false, fmt.Errorf("hostfs: read %q in %q: %w", virtualPath, m.DiskPath, readErr)
		}
		return data, true, nil
	}

	full := filepath.Join(m.DiskPath, localRel)
	f, openErr := os.Open(full)
	if openErr != nil {
		if errors.Is(openErr, fs.ErrNotExist) || isNonDirOSAncestor(m.DiskPath, localRel) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("hostfs: open %q: %w", full, openErr)
	}
	defer f.Close()

	info, infoErr := f.Stat()
	if infoErr != nil {
		return nil, false, fmt.Errorf("hostfs: stat %q: %w", full, infoErr)
	}
	if info.IsDir() {
		return nil, false, nil
	}
	data, readErr := io.ReadAll(f)
	if readErr != nil {
		return nil, false, fmt.Errorf("hostfs: read %q: %w", full, readErr)
	}
	return data, true, nil
}

func (r *Resolver) readExactMappingFile(diskFile string) ([]byte, bool, error) {
	if !r.opts.AllowExternalSymlinks {
		linfo, lErr := os.Lstat(diskFile)
		if lErr != nil {
			if errors.Is(lErr, fs.ErrNotExist) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("hostfs: lstat %q: %w", diskFile, lErr)
		}
		if linfo.Mode()&fs.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("hostfs: symlink %q rejected when AllowExternalSymlinks is false", diskFile)
		}
		if linfo.IsDir() {
			return nil, false, nil
		}
	}
	f, err := os.Open(diskFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("hostfs: open %q: %w", diskFile, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("hostfs: stat %q: %w", diskFile, err)
	}
	if info.IsDir() {
		return nil, false, nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, false, fmt.Errorf("hostfs: read %q: %w", diskFile, err)
	}
	return data, true, nil
}

func (r *Resolver) probeDiskCandidate(m Mapping, virtualPath string) (string, os.FileInfo, bool, error) {
	relSlash, exact, matched := matchVirtualPrefix(virtualPath, m.VirtualPrefix)
	if !matched {
		return "", nil, false, nil
	}
	if exact {
		if !r.opts.AllowExternalSymlinks {
			linfo, err := os.Lstat(m.DiskPath)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return "", nil, false, nil
				}
				return "", nil, false, err
			}
			if linfo.Mode()&fs.ModeSymlink != 0 {
				return "", nil, false, fmt.Errorf("hostfs: symlink %q rejected when AllowExternalSymlinks is false", m.DiskPath)
			}
			if linfo.IsDir() {
				return "", nil, false, nil
			}
			return m.DiskPath, linfo, true, nil
		}
		info, err := os.Stat(m.DiskPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", nil, false, nil
			}
			return "", nil, false, err
		}
		if info.IsDir() {
			return "", nil, false, nil
		}
		return m.DiskPath, info, true, nil
	}

	localRel, err := filepath.Localize(relSlash)
	if err != nil {
		return "", nil, false, nil
	}
	rootInfo, statErr := os.Stat(m.DiskPath)
	if statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return "", nil, false, nil
		}
		return "", nil, false, statErr
	}
	if !rootInfo.IsDir() {
		return "", nil, false, nil
	}

	full := filepath.Join(m.DiskPath, localRel)
	if !r.opts.AllowExternalSymlinks {
		root, rootErr := os.OpenRoot(m.DiskPath)
		if rootErr != nil {
			if errors.Is(rootErr, fs.ErrNotExist) {
				return "", nil, false, nil
			}
			return "", nil, false, rootErr
		}
		defer root.Close()

		info, sErr := root.Stat(localRel)
		if sErr != nil {
			if errors.Is(sErr, fs.ErrNotExist) || isNonDirRootAncestor(root, localRel) {
				return "", nil, false, nil
			}
			return "", nil, false, sErr
		}
		if info.IsDir() {
			return "", nil, false, nil
		}
		return full, info, true, nil
	}

	info, sErr := os.Stat(full)
	if sErr != nil {
		if errors.Is(sErr, fs.ErrNotExist) || isNonDirOSAncestor(m.DiskPath, localRel) {
			return "", nil, false, nil
		}
		return "", nil, false, sErr
	}
	if info.IsDir() {
		return "", nil, false, nil
	}
	return full, info, true, nil
}

func isNonDirRootAncestor(root *os.Root, localRel string) bool {
	for dir := filepath.Dir(localRel); dir != "." && dir != ""; dir = filepath.Dir(dir) {
		st, err := root.Stat(dir)
		if err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func isNonDirOSAncestor(rootDisk, localRel string) bool {
	for dir := filepath.Dir(localRel); dir != "." && dir != ""; dir = filepath.Dir(dir) {
		st, err := os.Stat(filepath.Join(rootDisk, dir))
		if err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func matchVirtualPrefix(virtualPath, prefix string) (relSlash string, exact bool, matched bool) {
	if prefix == "" {
		return virtualPath, false, true
	}
	if virtualPath == prefix {
		return "", true, true
	}
	if strings.HasPrefix(virtualPath, prefix+"/") {
		return virtualPath[len(prefix)+1:], false, true
	}
	return "", false, false
}

func joinVirtualPrefix(prefix, relSlash string) string {
	if prefix == "" {
		return relSlash
	}
	if relSlash == "" || relSlash == "." {
		return prefix
	}
	return prefix + "/" + relSlash
}

// normalizePreservingDotDot normalizes path separators, collapses repeated
// separators, and strips redundant "." segments without collapsing ".."
// segments so lexical parent traversal never masks non-existent or symlinked
// intermediate directories.
func normalizePreservingDotDot(p string) string {
	vol := filepath.VolumeName(p)
	rest := filepath.ToSlash(p[len(vol):])
	leadingSlash := strings.HasPrefix(rest, "/")
	var parts []string
	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "" || seg == "." {
			continue
		}
		parts = append(parts, seg)
	}
	joined := strings.Join(parts, string(filepath.Separator))
	if leadingSlash {
		if joined == "" {
			return vol + string(filepath.Separator)
		}
		return vol + string(filepath.Separator) + joined
	}
	if joined == "" {
		if vol != "" {
			return vol + "."
		}
		return "."
	}
	return vol + joined
}

func reverseMapDiskToVirtual(normDisk string, m Mapping) (string, bool) {
	if normDisk == m.DiskPath {
		if m.VirtualPrefix == "" || source.ValidatePath(m.VirtualPrefix) != nil {
			return "", false
		}
		return m.VirtualPrefix, true
	}
	var relNative string
	switch {
	case m.DiskPath == ".":
		if filepath.IsAbs(normDisk) || filepath.VolumeName(normDisk) != "" {
			return "", false
		}
		relNative = normDisk
	case strings.HasSuffix(m.DiskPath, string(filepath.Separator)):
		if !strings.HasPrefix(normDisk, m.DiskPath) {
			return "", false
		}
		relNative = normDisk[len(m.DiskPath):]
	default:
		prefix := m.DiskPath + string(filepath.Separator)
		if !strings.HasPrefix(normDisk, prefix) {
			return "", false
		}
		relNative = normDisk[len(prefix):]
	}
	relSlash := filepath.ToSlash(relNative)
	if source.ValidatePath(relSlash) != nil {
		return "", false
	}
	vp := joinVirtualPrefix(m.VirtualPrefix, relSlash)
	if source.ValidatePath(vp) != nil {
		return "", false
	}
	return vp, true
}

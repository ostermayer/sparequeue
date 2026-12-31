package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Shells count file blocks in different units. Measure a temporary soft
// limit in bytes, then cap both limits at 256 MiB before starting bwrap.
const fileLimits = `ulimit -n 256 && ulimit -S -f 1 || exit 1
while read -r a b c unit rest; do
  if [ "$a $b $c" = "Max file size" ]; then
    case "$unit" in 512|1024) ;; *) exit 1 ;; esac
    ulimit -f "$((268435456 / unit))" || exit 1
    break
  fi
done < /proc/self/limits
[ "$a $b $c" = "Max file size" ] && exec "$@"`

const memoryBytes = "1073741824" // of each writable folder in memory

// Command starts program in the sandbox. more names files that it can also read: only the probes need that.
func Command(ctx context.Context, spec Spec, more []string, program string, arguments ...string) (*exec.Cmd, error) {
	flags, err := bwrapFlags(spec, more)
	if err != nil {
		return nil, err
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, err
	}
	// Bound open files even before the server creates its socket. No path is shell code.
	args := append([]string{"-c", fileLimits, "sh", bwrap}, flags...)
	command := exec.CommandContext(ctx, "/bin/sh", append(append(args, "--", program), arguments...)...)
	command.Env = []string{}
	return command, nil
}

func bwrapFlags(spec Spec, more []string) ([]string, error) {
	modelMounts, err := spec.ModelMounts()
	if err != nil {
		return nil, err
	}
	flags := []string{
		"--unshare-all", "--hostname", "sparequeue", "--unshare-user", "--disable-userns", // no network, no other processes, no new namespaces
		"--die-with-parent", "--new-session", "--clearenv",
		"--setenv", "PATH", "/bin:/usr/bin", "--setenv", "HOME", spec.Scratch, "--setenv", "TMPDIR", spec.Scratch,
		"--setenv", "XDG_CACHE_HOME", spec.Scratch,
		"--proc", "/proc",
		"--dev", "/dev", "--size", memoryBytes, "--tmpfs", "/dev/shm",
	}
	flags = append(flags, runtimeFor(spec, more).flags()...)
	flags = append(flags, gpuFlags()...)
	// Mount only each chosen model file (binding HF cache blobs onto their shard names), never the whole folder.
	for _, m := range modelMounts {
		flags = append(flags, "--ro-bind", m.Source, m.Target)
	}
	llamaMount := spec.Llama
	if spec.singleLlamaFiles() {
		llamaMount = spec.Server()
	}
	for _, path := range append(append([]string{}, spec.Extra...), append(more, llamaMount, spec.Key)...) {
		flags = append(flags, "--ro-bind", path, path)
	}
	folder := filepath.Dir(spec.Socket)
	return append(flags,
		"--bind", folder, folder,
		"--size", memoryBytes, "--tmpfs", spec.Scratch,
		"--remount-ro", "/dev", "--remount-ro", "/", // both would be writable memory without a limit
		"--chdir", "/",
	), nil
}

// Writable is the folder outside the memory in which the model can write.
func Writable(spec Spec) string { return filepath.Dir(spec.Socket) }

// PrivateSocket gives the socket a second name that the sandbox can't reach. The model could replace its own name
// by a link to another socket of this user. A hard link always means the socket itself.
func PrivateSocket(spec Spec, private string) (string, error) {
	if err := os.Remove(private); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err := os.Link(spec.Socket, private); err != nil {
		return "", err
	}
	if err := mustBeSocket(private); err != nil {
		return "", err
	}
	// Unlink the public name and remove the empty directory. Linux leaves
	// the sandbox with a dead directory, even if it held a descriptor to it.
	// A server that left another entry behind cannot run.
	if err := os.Remove(spec.Socket); err != nil {
		return "", err
	}
	return private, os.Remove(filepath.Dir(spec.Socket))
}

// llamaProofFiles returns the exact files mounted for a single-file server.
func llamaProofFiles(spec Spec) []string {
	seen := map[string]bool{}
	if server := spec.Server(); server != "" {
		seen[server] = true
		addRegularOrLink(server, seen)
	}
	for _, p := range llamaSiblingLibs(spec.Llama) {
		seen[p] = true
	}
	for p := range runtimeFor(spec, nil).paths {
		seen[p] = true
	}
	return sortedKeys(seen)
}

// systemFacts change when the system could treat the sandbox differently.
func systemFacts(spec Spec) ([]string, error) {
	var facts []string
	for _, path := range []string{"/proc/sys/kernel/osrelease", "/proc/sys/kernel/version"} {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		facts = append(facts, string(data))
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, err
	}
	sum, err := hashFile(bwrap)
	if err != nil {
		return nil, err
	}
	shell, err := hashFile("/bin/sh")
	if err != nil {
		return nil, err
	}
	facts = append(facts, bwrap, sum, "/bin/sh", shell)
	facts = append(facts, gpuFlags()...)
	return append(facts, runtimeFor(spec, nil).flags()...), nil
}

// blocked are the errors with which this sandbox stops a probe: a missing file, network, process or permission.
var blocked = []error{
	syscall.EPERM, syscall.EACCES, syscall.ENOENT, syscall.EROFS, syscall.ENETUNREACH, syscall.ECONNREFUSED,
	syscall.EADDRNOTAVAIL, syscall.ESRCH, syscall.ENOSPC,
}

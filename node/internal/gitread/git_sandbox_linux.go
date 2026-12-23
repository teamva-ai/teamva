//go:build linux

package gitread

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const gitSandboxMaxObjectBytes int64 = 64 << 30

func platformGitSandboxSupported() bool { return true }

func trustedGitExecutablePaths() []string { return []string{"/usr/bin/git", "/bin/git"} }

func platformTrustedGitExecutable(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && info.Mode().Perm()&0o022 == 0
}

type sandboxBoundDirectories struct {
	workTree string
	objects  string
}

func bindSandboxHandles(ctx context.Context, files []*os.File, _ string, budget *sandboxBudget) (sandboxBoundDirectories, error) {
	if len(files) != 4 {
		return sandboxBoundDirectories{}, errors.New("invalid Git sandbox descriptor set")
	}
	workTree, err := linuxBoundDirectoryPath(files[0])
	if err != nil {
		return sandboxBoundDirectories{}, err
	}
	if _, err := linuxBoundDirectoryPath(files[1]); err != nil {
		return sandboxBoundDirectories{}, err
	}
	if err := validateLinuxObjectDirectory(ctx, files[1], budget); err != nil {
		return sandboxBoundDirectories{}, err
	}
	// files[1] is passed via ExtraFiles[1], which os/exec binds to FD 4 in the
	// child Git process. Referencing /proc/self/fd/4 directly avoids copying
	// packfiles or loose objects into /tmp on every status/diff invocation.
	return sandboxBoundDirectories{workTree: workTree, objects: "/proc/self/fd/4"}, nil
}

func linuxBoundDirectoryPath(file *os.File) (string, error) {
	path := "/proc/" + strconv.Itoa(os.Getpid()) + "/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
	current, err := os.Stat(path)
	handleInfo, handleErr := file.Stat()
	if err != nil || handleErr != nil || !current.IsDir() || !os.SameFile(current, handleInfo) {
		return "", errors.New("cannot bind Git sandbox directory identity")
	}
	return path, nil
}

func validateLinuxObjectDirectory(ctx context.Context, source *os.File, budget *sandboxBudget) error {
	rootFD, err := unix.Openat(int(source.Fd()), ".",
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	root := os.NewFile(uintptr(rootFD), "git-object-root")
	if root == nil {
		unix.Close(rootFD)
		return errors.New("Git object root handle is unavailable")
	}
	defer root.Close()

	type queuedDirectory struct {
		source   *os.File
		relative string
	}
	queue := []queuedDirectory{{source: root}}
	var active *os.File
	defer func() {
		if active != nil && active != root {
			_ = active.Close()
		}
		for _, item := range queue {
			if item.source != root {
				_ = item.source.Close()
			}
		}
	}()
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		item := queue[0]
		queue = queue[1:]
		active = item.source
		entries, err := item.source.ReadDir(256)
		for {
			for _, entry := range entries {
				if budget.files >= gitSandboxMaxFiles {
					return gitError("git_metadata_too_large", "Git 对象数量超过安全快照预算", false)
				}
				name := entry.Name()
				var stat unix.Stat_t
				if statErr := unix.Fstatat(int(item.source.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); statErr != nil {
					return statErr
				}
				relative := name
				if item.relative != "" {
					relative = item.relative + "/" + name
				}
				parentBase := filepath.Base(filepath.Dir(relative))
				if parentBase == "info" && (name == "alternates" || name == "http-alternates") {
					return gitError("git_unsupported", "包含对象 alternates 的仓库暂不支持安全读取", false)
				}
				switch stat.Mode & unix.S_IFMT {
				case unix.S_IFDIR:
					fd, openErr := unix.Openat(int(item.source.Fd()), name,
						unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
					if openErr != nil {
						return openErr
					}
					var opened unix.Stat_t
					if statErr := unix.Fstat(fd, &opened); statErr != nil || opened.Mode&unix.S_IFMT != unix.S_IFDIR ||
						opened.Dev != stat.Dev || opened.Ino != stat.Ino {
						unix.Close(fd)
						return gitError("snapshot_expired", "Git 对象目录在读取期间被替换", true)
					}
					directory := os.NewFile(uintptr(fd), "git-object-directory")
					if directory == nil {
						unix.Close(fd)
						return errors.New("Git object directory handle is unavailable")
					}
					queue = append(queue, queuedDirectory{source: directory, relative: relative})
					budget.files++
				case unix.S_IFREG:
					if stat.Size < 0 || budget.objectBytes+stat.Size > gitSandboxMaxObjectBytes {
						return gitError("git_metadata_too_large", "Git 对象超过安全快照预算", false)
					}
					budget.files++
					budget.objectBytes += stat.Size
				default:
					return gitError("git_unsupported", "Git 对象目录包含不安全的特殊文件", false)
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			entries, err = item.source.ReadDir(256)
		}
		if item.source != root {
			_ = item.source.Close()
		}
		active = nil
	}
	return nil
}

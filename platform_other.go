//go:build !windows

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Non-Windows build: used only for development and testing.

var protectedTop = set("proc", "sys", "dev", "usr", "etc", "var", "lib", "bin", "sbin", "boot", "run", "snap", "opt")

func dataDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "faxina")
}

func longPath(p string) string { return p }

func skipTop(root, full, lname string) bool {
	return root == "/" && (lname == "proc" || lname == "sys" || lname == "dev" || lname == "run")
}

func listDrives() []Drive {
	root := os.Getenv("FAXINA_TEST_ROOT")
	if root == "" {
		root = "/"
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(root, &st); err != nil {
		return nil
	}
	if root != "/" {
		root = filepath.Clean(root) + "/"
	}
	return []Drive{{Root: root, Label: "Teste", Kind: "Disco local",
		Total: uint64(st.Blocks) * uint64(st.Bsize), Free: uint64(st.Bavail) * uint64(st.Bsize), System: true}}
}

func isCloudOnly(fs.FileInfo) bool               { return false }
func recycleBinSize(string) (int64, int64, bool) { return 0, 0, false }
func emptyRecycleBin(string) error               { return nil }
func isAdmin() bool                              { return os.Geteuid() == 0 }
func relaunchAdmin() error                       { return fmt.Errorf("não suportado") }
func openInExplorer(p string)                    { fmt.Println("abrir:", p) }
func runTool(tool string) error                  { fmt.Println("ferramenta:", tool); return nil }
func showError(msg string)                       { fmt.Fprintln(os.Stderr, msg) }
func openWindow(url string, _ bool) *window      { fmt.Println(url); return &window{started: time.Now()} }

func moveToRecycle(p string) error {
	if isDangerous(p) {
		return fmt.Errorf("local protegido")
	}
	dir := filepath.Join(os.TempDir(), "faxina-lixeira")
	_ = os.MkdirAll(dir, 0o755)
	return os.Rename(p, filepath.Join(dir, fmt.Sprintf("%d-%s", time.Now().UnixNano(), filepath.Base(p))))
}

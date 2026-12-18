//go:build windows

package main

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	shell32                   = syscall.NewLazyDLL("shell32.dll")
	user32                    = syscall.NewLazyDLL("user32.dll")
	procGetLogicalDrives      = kernel32.NewProc("GetLogicalDrives")
	procGetDriveTypeW         = kernel32.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceExW   = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumeInformationW = kernel32.NewProc("GetVolumeInformationW")
	procSetErrorMode          = kernel32.NewProc("SetErrorMode")
	procSHQueryRecycleBinW    = shell32.NewProc("SHQueryRecycleBinW")
	procSHEmptyRecycleBinW    = shell32.NewProc("SHEmptyRecycleBinW")
	procSHFileOperationW      = shell32.NewProc("SHFileOperationW")
	procIsUserAnAdmin         = shell32.NewProc("IsUserAnAdmin")
	procShellExecuteW         = shell32.NewProc("ShellExecuteW")
	procMessageBoxW           = user32.NewProc("MessageBoxW")
)

var protectedTop = set("windows", "program files", "program files (x86)", "programdata", "system volume information",
	"recovery", "perflogs", "msocache", "windows.old", "intel", "amd", "nvidia", "drivers", "boot", "efi")

func init() {
	// Don't show "insert a disk" dialogs for empty card readers.
	procSetErrorMode.Call(0x0001 | 0x8000)
}

func u16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func dataDir() string {
	if l := os.Getenv("LOCALAPPDATA"); l != "" {
		return filepath.Join(l, "Faxina")
	}
	return filepath.Join(os.TempDir(), "Faxina")
}

func longPath(p string) string {
	src := u16(p)
	buf := make([]uint16, 1024)
	n, err := syscall.GetLongPathName(src, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return p
	}
	return syscall.UTF16ToString(buf[:n])
}

func skipTop(root, full, lname string) bool {
	switch lname {
	case "$recycle.bin", "system volume information", "$winreagent", "config.msi", "$sysreset", "recovery",
		"windows.old", "$windows.~bt", "$windows.~ws", "$getcurrent", "$av_asw":
		return true
	}
	if w := os.Getenv("WINDIR"); w != "" && strings.EqualFold(filepath.Clean(full), filepath.Clean(w)) {
		return true
	}
	return false
}

func listDrives() []Drive {
	mask, _, _ := procGetLogicalDrives.Call()
	sys := strings.ToUpper(os.Getenv("SystemDrive"))
	var out []Drive
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + ":\\"
		p := u16(root)
		t, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(p)))
		kind := ""
		switch t {
		case 2:
			kind = "Removível"
		case 3:
			kind = "Disco local"
		default:
			continue
		}
		var free, total, totalFree uint64
		r, _, _ := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)),
			uintptr(unsafe.Pointer(&free)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&totalFree)))
		if r == 0 || total == 0 {
			continue
		}
		name := make([]uint16, 261)
		fsn := make([]uint16, 261)
		procGetVolumeInformationW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&name[0])), 261, 0, 0, 0,
			uintptr(unsafe.Pointer(&fsn[0])), 261)
		label := syscall.UTF16ToString(name)
		isSys := strings.EqualFold(root[:2], sys)
		if label == "" {
			if isSys {
				label = "Windows"
			} else {
				label = kind
			}
		}
		out = append(out, Drive{Root: root, Label: label, Kind: kind, Total: total, Free: totalFree, System: isSys})
	}
	return out
}

func isCloudOnly(info fs.FileInfo) bool {
	if d, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		const recallOnData, recallOnOpen, offline = 0x00400000, 0x00040000, 0x00001000
		return d.FileAttributes&(recallOnData|recallOnOpen|offline) != 0
	}
	return false
}

type shQueryRBInfo struct {
	cbSize   uint32
	size     int64
	numItems int64
}

func recycleBinSize(root string) (int64, int64, bool) {
	var q shQueryRBInfo
	q.cbSize = uint32(unsafe.Sizeof(q))
	r, _, _ := procSHQueryRecycleBinW.Call(uintptr(unsafe.Pointer(u16(root))), uintptr(unsafe.Pointer(&q)))
	if r != 0 {
		return 0, 0, false
	}
	return q.size, q.numItems, true
}

func emptyRecycleBin(root string) error {
	const flags = 0x1 | 0x2 | 0x4 // no confirmation, no progress UI, no sound
	r, _, _ := procSHEmptyRecycleBinW.Call(0, uintptr(unsafe.Pointer(u16(root))), flags)
	if r != 0 && uint32(r) != 0x8000FFFF { // E_UNEXPECTED = already empty
		return fmt.Errorf("não foi possível esvaziar a Lixeira (código 0x%X)", uint32(r))
	}
	return nil
}

type shFileOpStruct struct {
	hwnd                  uintptr
	wFunc                 uint32
	pFrom                 *uint16
	pTo                   *uint16
	fFlags                uint16
	fAnyOperationsAborted int32
	hNameMappings         uintptr
	lpszProgressTitle     *uint16
}

func moveToRecycle(p string) error {
	if isDangerous(p) {
		return fmt.Errorf("local protegido")
	}
	from, _ := syscall.UTF16FromString(p)
	from = append(from, 0) // double-null terminated list
	op := shFileOpStruct{
		wFunc:  3,                                                   // FO_DELETE
		pFrom:  &from[0],                                            //
		fFlags: 0x0040 | 0x0010 | 0x0004 | 0x0400 | 0x0200 | 0x4000, // ALLOWUNDO|NOCONFIRMATION|SILENT|NOERRORUI|NOCONFIRMMKDIR|WANTNUKEWARNING
	}
	r, _, _ := procSHFileOperationW.Call(uintptr(unsafe.Pointer(&op)))
	if r != 0 {
		return fmt.Errorf("não foi possível mover para a Lixeira (código %d)", r)
	}
	if op.fAnyOperationsAborted != 0 {
		return fmt.Errorf("operação cancelada")
	}
	return nil
}

func isAdmin() bool {
	r, _, _ := procIsUserAnAdmin.Call()
	return r != 0
}

func shellExecute(verb, file, args string, show int) error {
	var a uintptr
	if args != "" {
		a = uintptr(unsafe.Pointer(u16(args)))
	}
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(u16(verb))), uintptr(unsafe.Pointer(u16(file))), a, 0, uintptr(show))
	if r <= 32 {
		return fmt.Errorf("não foi possível executar (código %d)", r)
	}
	return nil
}

func relaunchAdmin() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return shellExecute("runas", exe, "", 1)
}

func openInExplorer(p string) {
	if fi, err := os.Stat(p); err == nil && fi.IsDir() {
		_ = exec.Command("explorer.exe", p).Start()
		return
	}
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + p + `"`}
	_ = cmd.Start()
}

func runTool(tool string) error {
	sysDrive := os.Getenv("SystemDrive")
	if sysDrive == "" {
		sysDrive = "C:"
	}
	switch tool {
	case "cleanmgr":
		return shellExecute("runas", "cleanmgr.exe", "/d "+strings.TrimSuffix(sysDrive, ":"), 1)
	case "hibernate":
		return shellExecute("runas", "cmd.exe", `/c powercfg.exe /hibernate off && echo. && echo Hibernacao desativada. O arquivo hiberfil.sys foi removido. && pause`, 1)
	case "dism":
		return shellExecute("runas", "cmd.exe", `/c echo Limpando componentes antigos do Windows. Isso pode levar varios minutos... && Dism.exe /Online /Cleanup-Image /StartComponentCleanup && echo. && echo Concluido. && pause`, 1)
	}
	return fmt.Errorf("ferramenta desconhecida")
}

func showError(msg string) {
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(msg))), uintptr(unsafe.Pointer(u16("Faxina"))), 0x10)
}

func findBrowser() string {
	var cands []string
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if b := os.Getenv(env); b != "" {
			cands = append(cands, filepath.Join(b, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
	}
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		if b := os.Getenv(env); b != "" {
			cands = append(cands, filepath.Join(b, "Google", "Chrome", "Application", "chrome.exe"))
		}
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

func openWindow(url string, _ bool) *window {
	w := &window{started: time.Now()}
	if b := findBrowser(); b != "" {
		profile := "janela"
		if isAdmin() {
			profile = "janela-admin"
		}
		cmd := exec.Command(b, "--app="+url, "--user-data-dir="+filepath.Join(dataDir(), profile),
			"--window-size=1280,880", "--no-first-run", "--no-default-browser-check",
			"--disable-features=Translate,msEdgeSidebarV2,msUndersideButton", "--disable-sync", "--lang=pt-BR")
		if err := cmd.Start(); err == nil {
			w.done = make(chan struct{})
			w.kill = func() { _ = cmd.Process.Kill() }
			go func() { _ = cmd.Wait(); close(w.done) }()
			return w
		}
	}
	_ = shellExecute("open", url, "", 1)
	return w
}

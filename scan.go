package main

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MB          = int64(1) << 20
	minItemSize = 512 * 1024
	sepS        = string(filepath.Separator)
)

type Drive struct {
	Root   string `json:"root"`
	Label  string `json:"label"`
	Kind   string `json:"kind"`
	Total  uint64 `json:"total"`
	Free   uint64 `json:"free"`
	System bool   `json:"system"`
}

type Item struct {
	ID     int      `json:"id"`
	Cat    string   `json:"cat"`
	Label  string   `json:"label"`
	Path   string   `json:"path"`
	Paths  []string `json:"paths"`
	Size   int64    `json:"size"`
	Files  int64    `json:"files"`
	Safety string   `json:"safety"` // seguro | provavel | revisar
	Action string   `json:"action"` // clear | delete | recycle | emptybin | tool
	Note   string   `json:"note,omitempty"`
	Mod    int64    `json:"mod,omitempty"`
	Group  int      `json:"group,omitempty"`
	Admin  bool     `json:"admin,omitempty"`
	Tool   string   `json:"tool,omitempty"`
	Done   bool     `json:"-"`
}

type TreeNode struct {
	Name     string      `json:"name"`
	Path     string      `json:"path"`
	Size     int64       `json:"size"`
	File     bool        `json:"file,omitempty"`
	Children []*TreeNode `json:"children,omitempty"`
}

type DriveOverview struct {
	Drive   Drive       `json:"drive"`
	Counted int64       `json:"counted"`
	Files   int64       `json:"files"`
	Nodes   []*TreeNode `json:"nodes"`
}

type Results struct {
	Items     []*Item
	Overview  []*DriveOverview
	Elapsed   float64
	Cancelled bool
	Denied    int64
}

type fileRec struct {
	path string
	size int64
	mod  time.Time
}

type driveAcc struct {
	drive   Drive
	root    string
	tree    map[string]int64
	files   map[string]bool // tree keys that are files (root level)
	counted int64
	nfiles  int64
}

type local struct {
	acc     *driveAcc
	root    string
	rootLow string
	tree    map[string]int64
	lastDir string
	lastAnc []string
	bytes   int64
	files   int64
	items   []*Item
	agg     map[string]*Item
	dups    []fileRec
	large   []fileRec
}

type Scanner struct {
	drives    []Drive
	dups      bool
	largeMin  int64
	now       time.Time
	start     time.Time
	cancel    atomic.Bool
	files     atomic.Int64
	bytes     atomic.Int64
	denied    atomic.Int64
	hashDone  atomic.Int64
	hashTotal atomic.Int64

	mu      sync.Mutex
	phase   string
	current string
	items   []*Item
	agg     map[string]*Item
	dupC    []fileRec
	largeC  []fileRec
	claimed map[string]bool
	accs    []*driveAcc
}

func newScanner(drives []Drive, dups bool, largeMin int64) *Scanner {
	return &Scanner{
		drives: drives, dups: dups, largeMin: largeMin,
		now: time.Now(), start: time.Now(),
		agg: map[string]*Item{}, claimed: map[string]bool{},
	}
}

func (s *Scanner) setPhase(p string) {
	s.mu.Lock()
	s.phase = p
	s.current = ""
	s.mu.Unlock()
}

func (s *Scanner) setCurrent(p string) {
	s.mu.Lock()
	s.current = p
	s.mu.Unlock()
}

// ---------------------------------------------------------------- helpers

func lower(s string) string { return strings.ToLower(s) }

func newItem(cat, label, path string, size, files int64, safety, action, note string) *Item {
	return &Item{Cat: cat, Label: label, Path: path, Paths: []string{path}, Size: size, Files: files,
		Safety: safety, Action: action, Note: note}
}

func days(now, t time.Time) int { return int(now.Sub(t).Hours() / 24) }

func dirSize(p string) (int64, int64) {
	info, err := os.Lstat(p)
	if err != nil {
		return 0, 0
	}
	if !info.IsDir() {
		if isCloudOnly(info) {
			return 0, 0
		}
		return info.Size(), 1
	}
	var size, n int64
	_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if fi, e := d.Info(); e == nil && !isCloudOnly(fi) {
				size += fi.Size()
				n++
			}
		}
		return nil
	})
	return size, n
}

func (s *Scanner) inSelected(p string) bool {
	lp := lower(p)
	for _, d := range s.drives {
		r := lower(d.Root)
		if strings.HasPrefix(lp, r) || lp+sepS == r {
			return true
		}
	}
	return false
}

func driveOf(p string) string {
	v := filepath.VolumeName(p)
	if v == "" {
		return "/"
	}
	return strings.ToUpper(v)
}

// isProtected: places where heuristics never suggest anything (system, programs, app data, games, repos).
func isProtected(rootLow, p string) bool {
	lp := lower(p)
	rel := strings.TrimPrefix(lp, rootLow)
	rel = strings.TrimPrefix(rel, sepS)
	first := rel
	if i := strings.Index(rel, sepS); i >= 0 {
		first = rel[:i]
	}
	if protectedTop[first] || strings.HasPrefix(first, "$") {
		return true
	}
	for _, seg := range protectedSegs {
		if strings.Contains(lp, seg) {
			return true
		}
	}
	return false
}

var protectedSegs = []string{
	sepS + "appdata" + sepS, sepS + ".git" + sepS, sepS + "steamapps" + sepS, sepS + "steamlibrary" + sepS,
	sepS + "epic games" + sepS, sepS + "riot games" + sepS, sepS + "xboxgames" + sepS, sepS + "gog games" + sepS,
	sepS + "ea games" + sepS, sepS + "ubisoft" + sepS, sepS + "battle.net" + sepS, sepS + "windowsapps" + sepS,
	sepS + "onedrivetemp" + sepS,
}

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var (
	installerExt = set(".exe", ".msi", ".msix", ".msixbundle", ".appx", ".appxbundle")
	archiveExt   = set(".zip", ".rar", ".7z", ".iso", ".img", ".tar", ".gz", ".xz")
	partialExt   = set(".crdownload", ".part", ".partial", ".download", ".opdownload")
	dupExt       = set(".jpg", ".jpeg", ".png", ".gif", ".heic", ".heif", ".webp", ".bmp", ".tif", ".tiff",
		".raw", ".cr2", ".cr3", ".nef", ".arw", ".dng", ".orf", ".rw2", ".psd", ".ai", ".svg",
		".mp4", ".mov", ".mkv", ".avi", ".wmv", ".webm", ".m4v", ".mts", ".m2ts", ".3gp", ".flv",
		".mp3", ".wav", ".flac", ".m4a", ".aac", ".ogg", ".wma", ".aiff",
		".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".odt", ".ods", ".odp", ".epub", ".mobi",
		".zip", ".rar", ".7z", ".iso", ".exe", ".msi", ".apk")
	smallInteresting = set(".tmp", ".dmp", ".mdmp", ".crdownload", ".part", ".partial", ".download",
		".opdownload", ".exe", ".msi", ".msix", ".msixbundle", ".appx", ".appxbundle")
	videoExt = set(".mp4", ".mov", ".mkv", ".avi", ".wmv", ".webm", ".m4v", ".mts", ".m2ts", ".braw", ".r3d", ".mxf")
	vmExt    = set(".vdi", ".vmdk", ".vhd", ".vhdx", ".qcow2", ".avhdx")
)

// ---------------------------------------------------------------- run

func (s *Scanner) Run() *Results {
	s.setPhase("Verificando caches e arquivos temporários")
	s.scanKnown()
	if !s.cancel.Load() {
		s.setPhase("Verificando a Lixeira")
		s.scanRecycle()
	}
	if !s.cancel.Load() {
		s.setPhase("Analisando todos os arquivos das unidades")
		var wg sync.WaitGroup
		for _, d := range s.drives {
			acc := &driveAcc{drive: d, root: d.Root, tree: map[string]int64{}, files: map[string]bool{}}
			s.accs = append(s.accs, acc)
			wg.Add(1)
			go func() { defer wg.Done(); s.walkDrive(acc) }()
		}
		wg.Wait()
	}
	if s.dups && !s.cancel.Load() {
		s.findDups()
	}
	s.setPhase("Organizando resultados")
	s.findLarge()

	for _, it := range s.agg {
		if it.Size >= minItemSize {
			s.items = append(s.items, it)
		}
	}
	var items []*Item
	for _, it := range s.items {
		if it.Size >= minItemSize || it.Action == "tool" || it.Action == "emptybin" {
			items = append(items, it)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if catOrder[a.Cat] != catOrder[b.Cat] {
			return catOrder[a.Cat] < catOrder[b.Cat]
		}
		if a.Cat == "duplicates" && a.Group != b.Group {
			if a.Size != b.Size {
				return a.Size > b.Size
			}
			return a.Group < b.Group
		}
		return a.Size > b.Size
	})
	for i, it := range items {
		it.ID = i + 1
	}
	res := &Results{Items: items, Elapsed: time.Since(s.start).Seconds(), Cancelled: s.cancel.Load(), Denied: s.denied.Load()}
	for _, acc := range s.accs {
		res.Overview = append(res.Overview, buildOverview(acc))
	}
	return res
}

var catOrder = map[string]int{
	"recycle": 1, "temp": 2, "browser": 3, "appcache": 4, "system": 5, "dumps": 6, "media": 7,
	"devcache": 8, "devjunk": 9, "logs": 10, "downloads": 11, "duplicates": 12, "large": 13,
}

// ---------------------------------------------------------------- known locations

type known struct {
	cat, label, safety, action, note, tool string
	patterns                               []string
	admin, perMatch                        bool
}

func j(base string, parts ...string) string {
	if base == "" {
		return ""
	}
	return filepath.Join(append([]string{base}, parts...)...)
}

func envPath(name string) string {
	v := os.Getenv(name)
	if v == "" {
		return ""
	}
	return longPath(v)
}

func chromium(base string) []string {
	return []string{
		j(base, "*", "Cache"), j(base, "*", "Code Cache"), j(base, "*", "GPUCache"),
		j(base, "*", "DawnCache"), j(base, "*", "DawnGraphiteCache"), j(base, "*", "DawnWebGPUCache"),
		j(base, "ShaderCache"), j(base, "GrShaderCache"), j(base, "GraphiteDawnCache"),
	}
}

func electron(base string) []string {
	return []string{j(base, "Cache"), j(base, "Code Cache"), j(base, "GPUCache"), j(base, "DawnCache")}
}

func buildKnown() []known {
	L, R := envPath("LOCALAPPDATA"), envPath("APPDATA")
	W := envPath("WINDIR")
	PD, U := envPath("ProgramData"), envPath("USERPROFILE")
	SD := os.Getenv("SystemDrive")
	if SD != "" {
		SD += sepS
	}
	PF86 := envPath("ProgramFiles(x86)")
	const cacheNote = "Não apaga senhas, favoritos, histórico nem logins. Feche o navegador antes para limpar tudo."
	ks := []known{
		{cat: "temp", label: "Temporários do usuário", safety: "seguro", action: "clear",
			note:     "Sobras de instalações e programas. Arquivos em uso são ignorados.",
			patterns: []string{envPath("TEMP"), j(L, "Temp")}},
		{cat: "temp", label: "Temporários do Windows", safety: "seguro", action: "clear", admin: true,
			note: "Pasta Temp do sistema. Arquivos em uso são ignorados.", patterns: []string{j(W, "Temp")}},

		{cat: "browser", label: "Google Chrome", safety: "seguro", action: "clear", note: cacheNote,
			patterns: chromium(j(L, "Google", "Chrome", "User Data"))},
		{cat: "browser", label: "Microsoft Edge", safety: "seguro", action: "clear", note: cacheNote,
			patterns: chromium(j(L, "Microsoft", "Edge", "User Data"))},
		{cat: "browser", label: "Brave", safety: "seguro", action: "clear", note: cacheNote,
			patterns: chromium(j(L, "BraveSoftware", "Brave-Browser", "User Data"))},
		{cat: "browser", label: "Vivaldi", safety: "seguro", action: "clear", note: cacheNote,
			patterns: chromium(j(L, "Vivaldi", "User Data"))},
		{cat: "browser", label: "Opera", safety: "seguro", action: "clear", note: cacheNote,
			patterns: append(electron(j(L, "Opera Software", "Opera Stable")), electron(j(L, "Opera Software", "Opera GX Stable"))...)},
		{cat: "browser", label: "Firefox", safety: "seguro", action: "clear", note: cacheNote,
			patterns: []string{j(L, "Mozilla", "Firefox", "Profiles", "*", "cache2"), j(L, "Mozilla", "Firefox", "Profiles", "*", "startupCache"), j(L, "Mozilla", "Firefox", "Profiles", "*", "thumbnails")}},
		{cat: "browser", label: "Cache de internet do Windows", safety: "seguro", action: "clear",
			note: "Cache antigo usado por componentes do Windows.", patterns: []string{j(L, "Microsoft", "Windows", "INetCache")}},

		{cat: "appcache", label: "Discord", safety: "seguro", action: "clear", note: "Feche o Discord antes.", patterns: electron(j(R, "discord"))},
		{cat: "appcache", label: "Microsoft Teams", safety: "seguro", action: "clear", note: "Feche o Teams antes.", patterns: electron(j(R, "Microsoft", "Teams"))},
		{cat: "appcache", label: "Slack", safety: "seguro", action: "clear", note: "Feche o Slack antes.", patterns: electron(j(R, "Slack"))},
		{cat: "appcache", label: "Spotify", safety: "seguro", action: "clear", note: "Músicas em cache são baixadas de novo ao tocar. Downloads offline ficam em outra pasta.", patterns: []string{j(L, "Spotify", "Data")}},
		{cat: "appcache", label: "Visual Studio Code", safety: "seguro", action: "clear", note: "Caches e logs do VS Code. Extensões e configurações não são afetadas.",
			patterns: append(electron(j(R, "Code")), j(R, "Code", "CachedData"), j(R, "Code", "CachedExtensionVSIXs"), j(R, "Code", "logs"))},
		{cat: "appcache", label: "Steam (cache web)", safety: "seguro", action: "clear", note: "Cache da loja e do navegador interno da Steam. Jogos não são afetados.",
			patterns: []string{j(PF86, "Steam", "appcache", "httpcache"), j(L, "Steam", "htmlcache")}},
		{cat: "appcache", label: "Cache de shaders do DirectX", safety: "seguro", action: "clear", note: "Recriado automaticamente pelos jogos (o primeiro carregamento pode ficar um pouco mais lento).",
			patterns: []string{j(L, "D3DSCache")}},
		{cat: "appcache", label: "Cache de shaders da NVIDIA", safety: "seguro", action: "clear", note: "Recriado automaticamente pelos jogos.",
			patterns: []string{j(L, "NVIDIA", "DXCache"), j(L, "NVIDIA", "GLCache"), j(L, "NVIDIA Corporation", "NV_Cache"), j(PD, "NVIDIA Corporation", "NV_Cache")}},
		{cat: "appcache", label: "Cache de shaders da AMD", safety: "seguro", action: "clear", note: "Recriado automaticamente pelos jogos.",
			patterns: []string{j(L, "AMD", "DxCache"), j(L, "AMD", "DxcCache"), j(L, "AMD", "GLCache"), j(L, "AMD", "VkCache")}},
		{cat: "appcache", label: "Miniaturas do Explorador", safety: "seguro", action: "delete", note: "Miniaturas de fotos e vídeos. São recriadas quando você abre as pastas. Arquivos em uso serão ignorados.",
			patterns: []string{j(L, "Microsoft", "Windows", "Explorer", "thumbcache_*.db")}},

		{cat: "system", label: "Arquivos de instalação do Windows Update", safety: "seguro", action: "clear", admin: true,
			note: "Atualizações já baixadas e instaladas.", patterns: []string{j(W, "SoftwareDistribution", "Download")}},
		{cat: "system", label: "Otimização de Entrega", safety: "seguro", action: "clear", admin: true,
			note:     "Cópias de atualizações compartilhadas com outros PCs.",
			patterns: []string{j(W, "ServiceProfiles", "NetworkService", "AppData", "Local", "Microsoft", "Windows", "DeliveryOptimization", "Cache")}},
		{cat: "system", label: "Relatórios de erro do Windows", safety: "seguro", action: "clear", admin: true,
			note: "Relatórios de problemas já enviados ou na fila.",
			patterns: []string{j(PD, "Microsoft", "Windows", "WER", "ReportArchive"), j(PD, "Microsoft", "Windows", "WER", "ReportQueue"),
				j(L, "Microsoft", "Windows", "WER", "ReportArchive"), j(L, "Microsoft", "Windows", "WER", "ReportQueue")}},
		{cat: "system", label: "Logs antigos de manutenção do Windows", safety: "provavel", action: "delete", admin: true,
			note: "Logs compactados de atualizações antigas.", patterns: []string{j(W, "Logs", "CBS", "CbsPersist_*")}},

		{cat: "dumps", label: "Despejos de memória do sistema", safety: "seguro", action: "delete", admin: true,
			note:     "Criados quando o Windows travou (tela azul). Só servem para diagnóstico.",
			patterns: []string{j(W, "Minidump"), j(W, "MEMORY.DMP"), j(W, "LiveKernelReports")}},
		{cat: "dumps", label: "Despejos de programas que travaram", safety: "seguro", action: "clear",
			note: "Só servem para diagnóstico.", patterns: []string{j(L, "CrashDumps")}},

		{cat: "media", label: "Cache de mídia da Adobe", safety: "seguro", action: "clear",
			note:     "Premiere/After Effects recriam quando necessário. Feche os programas da Adobe antes.",
			patterns: []string{j(R, "Adobe", "Common", "Media Cache Files"), j(R, "Adobe", "Common", "Media Cache"), j(R, "Adobe", "Common", "Peak Files")}},

		{cat: "devcache", label: "Cache do npm", safety: "seguro", action: "clear", note: "Pacotes são baixados de novo quando necessário.", patterns: []string{j(L, "npm-cache")}},
		{cat: "devcache", label: "Cache do Yarn", safety: "seguro", action: "clear", note: "Pacotes são baixados de novo quando necessário.", patterns: []string{j(L, "Yarn", "Cache")}},
		{cat: "devcache", label: "Cache do pip (Python)", safety: "seguro", action: "clear", note: "Pacotes são baixados de novo quando necessário.", patterns: []string{j(L, "pip", "Cache")}},
		{cat: "devcache", label: "Cache HTTP do NuGet", safety: "seguro", action: "clear", note: "Baixado de novo quando necessário.",
			patterns: []string{j(L, "NuGet", "v3-cache"), j(L, "NuGet", "Cache"), j(L, "NuGet", "plugins-cache")}},
		{cat: "devcache", label: "Pacotes NuGet (.nuget)", safety: "provavel", action: "clear", note: "Restaurados automaticamente no próximo build (precisa de internet).", patterns: []string{j(U, ".nuget", "packages")}},
		{cat: "devcache", label: "Caches do Gradle", safety: "provavel", action: "clear", note: "Baixados de novo no próximo build (precisa de internet).", patterns: []string{j(U, ".gradle", "caches")}},
		{cat: "devcache", label: "Cache de compilação do Go", safety: "seguro", action: "clear", note: "Recriado automaticamente.", patterns: []string{j(L, "go-build")}},
		{cat: "devcache", label: "Módulos do Go", safety: "provavel", action: "clear", note: "Baixados de novo quando necessário.", patterns: []string{j(U, "go", "pkg", "mod")}},
		{cat: "devcache", label: "Cache do Android", safety: "seguro", action: "clear", note: "Recriado automaticamente.", patterns: []string{j(U, ".android", "cache")}},
		{cat: "devcache", label: "Pasta .cache", safety: "revisar", action: "clear", perMatch: true,
			note: "Cache de ferramentas. Pode conter modelos de IA ou pacotes grandes que terão de ser baixados de novo.", patterns: []string{j(U, ".cache", "*")}},

		{cat: "system", label: "Instalação anterior do Windows (Windows.old)", safety: "provavel", action: "tool", tool: "cleanmgr", admin: true,
			note:     "Depois de apagar, não dá para voltar à versão anterior do Windows. Use a Limpeza de Disco → \"Limpar arquivos do sistema\" → \"Instalações anteriores do Windows\".",
			patterns: []string{j(SD, "Windows.old")}},
		{cat: "system", label: "Sobras de atualização do Windows", safety: "seguro", action: "tool", tool: "cleanmgr", admin: true,
			note:     "Pastas temporárias de upgrade. Use a Limpeza de Disco → \"Limpar arquivos do sistema\" → \"Arquivos temporários de instalação do Windows\".",
			patterns: []string{j(SD, "$Windows.~BT"), j(SD, "$Windows.~WS")}},
		{cat: "system", label: "Arquivo de hibernação (hiberfil.sys)", safety: "revisar", action: "tool", tool: "hibernate", admin: true,
			note:     "Desativar a hibernação remove este arquivo, mas também desliga a Inicialização Rápida do Windows. Só faça se não usa hibernar.",
			patterns: []string{j(SD, "hiberfil.sys")}},
	}
	return ks
}

func (s *Scanner) scanKnown() {
	seen := map[string]bool{}
	for _, k := range buildKnown() {
		if s.cancel.Load() {
			return
		}
		var paths []string
		for _, pat := range k.patterns {
			if pat == "" {
				continue
			}
			var matches []string
			if strings.ContainsAny(pat, "*?[") {
				matches, _ = filepath.Glob(pat)
			} else if _, err := os.Lstat(pat); err == nil {
				matches = []string{pat}
			}
			for _, m := range matches {
				lm := lower(m)
				if seen[lm] || !s.inSelected(m) {
					continue
				}
				if k.perMatch {
					if fi, err := os.Stat(m); err != nil || !fi.IsDir() {
						continue
					}
				}
				seen[lm] = true
				paths = append(paths, m)
			}
		}
		if len(paths) == 0 {
			continue
		}
		mk := func(label string, ps []string) {
			var size, n int64
			for _, p := range ps {
				s.setCurrent(p)
				a, b := dirSize(p)
				size += a
				n += b
			}
			if size < minItemSize && !(k.action == "tool" && size > 0) {
				return
			}
			it := &Item{Cat: k.cat, Label: label, Path: ps[0], Paths: ps, Size: size, Files: n,
				Safety: k.safety, Action: k.action, Note: k.note, Admin: k.admin, Tool: k.tool}
			if len(ps) > 1 {
				it.Path = fmt.Sprintf("%d locais", len(ps))
			}
			s.items = append(s.items, it)
			for _, p := range ps {
				s.claimed[lower(p)] = true
			}
		}
		if k.perMatch {
			for _, p := range paths {
				mk(k.label+": "+filepath.Base(p), []string{p})
			}
		} else {
			mk(k.label, paths)
		}
	}
	// Windows component store cleanup (no size known in advance).
	for _, d := range s.drives {
		if d.System && os.Getenv("WINDIR") != "" {
			s.items = append(s.items, &Item{Cat: "system", Label: "Limpeza de componentes do Windows (WinSxS)",
				Path: filepath.Join(envPath("WINDIR"), "WinSxS"), Paths: []string{filepath.Join(envPath("WINDIR"), "WinSxS")},
				Safety: "seguro", Action: "tool", Tool: "dism", Admin: true,
				Note: "Remove versões antigas de componentes substituídos por atualizações. Usa a ferramenta oficial do Windows (DISM) e pode levar alguns minutos. O espaço liberado varia."})
		}
	}
}

func (s *Scanner) scanRecycle() {
	for _, d := range s.drives {
		size, n, ok := recycleBinSize(d.Root)
		if !ok || size <= 0 {
			continue
		}
		s.items = append(s.items, &Item{Cat: "recycle", Label: "Lixeira (" + strings.TrimSuffix(d.Root, sepS) + ")",
			Path: d.Root, Paths: []string{d.Root}, Size: size, Files: n, Safety: "seguro", Action: "emptybin",
			Note: fmt.Sprintf("%d item(ns) que você já apagou e ainda ocupam espaço.", n)})
	}
}

// ---------------------------------------------------------------- full walk

func (s *Scanner) walkDrive(acc *driveAcc) {
	root := acc.root
	entries, err := os.ReadDir(root)
	if err != nil {
		s.denied.Add(1)
		return
	}
	rl := s.newLocal(acc)
	jobs := make(chan string, len(entries))
	for _, e := range entries {
		full := filepath.Join(root, e.Name())
		if e.IsDir() {
			if skipTop(root, full, lower(e.Name())) {
				continue
			}
			jobs <- full
		} else if e.Type().IsRegular() {
			info, err := e.Info()
			if err != nil || isCloudOnly(info) {
				continue
			}
			s.handleFile(full, e.Name(), info, rl)
			if info.Size() >= 50*MB {
				rl.tree[full] += info.Size()
				acc.files[full] = true
			}
		}
	}
	close(jobs)
	var wg sync.WaitGroup
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := s.newLocal(acc)
			for dir := range jobs {
				if s.cancel.Load() {
					continue
				}
				s.walkTree(dir, l)
			}
			s.merge(l)
		}()
	}
	wg.Wait()
	s.merge(rl)
}

func (s *Scanner) newLocal(acc *driveAcc) *local {
	return &local{acc: acc, root: acc.root, rootLow: lower(acc.root), tree: map[string]int64{}, agg: map[string]*Item{}}
}

func (s *Scanner) merge(l *local) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range l.tree {
		l.acc.tree[k] += v
	}
	l.acc.counted += l.bytes
	l.acc.nfiles += l.files
	s.items = append(s.items, l.items...)
	for k, it := range l.agg {
		if ex, ok := s.agg[k]; ok {
			ex.Size += it.Size
			ex.Files += it.Files
			ex.Paths = append(ex.Paths, it.Paths...)
			ex.Path = fmt.Sprintf("%d locais", len(ex.Paths))
		} else {
			s.agg[k] = it
		}
	}
	s.dupC = append(s.dupC, l.dups...)
	s.largeC = append(s.largeC, l.large...)
}

func (s *Scanner) account(l *local, p string, size int64) {
	l.files++
	l.bytes += size
	s.bytes.Add(size)
	if n := s.files.Add(1); n%2000 == 0 {
		s.setCurrent(p)
	}
	dir := filepath.Dir(p)
	if dir != l.lastDir {
		l.lastDir = dir
		l.lastAnc = l.lastAnc[:0]
		rel, err := filepath.Rel(l.root, dir)
		if err == nil && rel != "." {
			parts := strings.Split(rel, sepS)
			if len(parts) > 4 {
				parts = parts[:4]
			}
			cur := l.root
			for _, pt := range parts {
				cur = filepath.Join(cur, pt)
				l.lastAnc = append(l.lastAnc, cur)
			}
		}
	}
	for _, a := range l.lastAnc {
		l.tree[a] += size
	}
}

func (s *Scanner) walkTree(dir string, l *local) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if s.cancel.Load() {
			return filepath.SkipAll
		}
		if err != nil {
			s.denied.Add(1)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if s.handleSpecialDir(p, d, l) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		s.handleFile(p, d.Name(), info, l)
		return nil
	})
}

func (s *Scanner) subWalk(dir string, l *local) (int64, int64) {
	var size, n int64
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if s.cancel.Load() {
			return filepath.SkipAll
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if fi, e := d.Info(); e == nil && !isCloudOnly(fi) {
				s.account(l, p, fi.Size())
				size += fi.Size()
				n++
			}
		}
		return nil
	})
	return size, n
}

func (l *local) addAgg(key, cat, label, safety, note, p string, size, n int64) {
	k := key + "|" + l.root
	it, ok := l.agg[k]
	if !ok {
		it = &Item{Cat: cat, Label: label, Safety: safety, Action: "delete", Note: note}
		l.agg[k] = it
	}
	it.Size += size
	it.Files += n
	it.Paths = append(it.Paths, p)
	it.Path = fmt.Sprintf("%d locais", len(it.Paths))
	if len(it.Paths) == 1 {
		it.Path = p
	}
}

func (s *Scanner) handleSpecialDir(p string, d fs.DirEntry, l *local) bool {
	name := lower(d.Name())
	switch name {
	case "node_modules", "__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", "cacheclip", "proxymedia":
	default:
		return false
	}
	if isProtected(l.rootLow, p) {
		return false
	}
	size, n := s.subWalk(p, l)
	var mod time.Time
	if fi, err := d.Info(); err == nil {
		mod = fi.ModTime()
	}
	parent := filepath.Base(filepath.Dir(p))
	switch name {
	case "node_modules":
		if size < MB {
			return true
		}
		age := days(s.now, mod)
		safety := "revisar"
		note := fmt.Sprintf("Dependências do projeto \"%s\". Podem ser reinstaladas com \"npm install\".", parent)
		if age > 60 {
			safety = "provavel"
			note += fmt.Sprintf(" Sem alterações há %d dias.", age)
		}
		it := newItem("devjunk", "node_modules — "+parent, p, size, n, safety, "delete", note)
		it.Mod = mod.Unix()
		l.items = append(l.items, it)
	case "cacheclip":
		l.items = append(l.items, newItem("media", "Cache do DaVinci Resolve — "+parent, p, size, n, "seguro", "delete",
			"Cache de renderização. O DaVinci recria quando necessário. Feche o DaVinci Resolve antes."))
	case "proxymedia":
		l.items = append(l.items, newItem("media", "Proxies do DaVinci Resolve — "+parent, p, size, n, "provavel", "delete",
			"Versões leves dos vídeos para editar. Podem ser geradas de novo, mas isso leva tempo."))
	default:
		l.addAgg("pycache", "devjunk", "Caches do Python (__pycache__ e similares)", "seguro",
			"Arquivos compilados pelo Python, recriados automaticamente.", p, size, n)
	}
	return true
}

func (s *Scanner) handleFile(p, name string, info fs.FileInfo, l *local) {
	if isCloudOnly(info) {
		return
	}
	size := info.Size()
	s.account(l, p, size)
	lname := lower(name)
	ext := filepath.Ext(lname)
	if size < MB && !smallInteresting[ext] && lname != "thumbs.db" {
		return
	}
	if isProtected(l.rootLow, p) {
		return
	}
	mod := info.ModTime()
	age := days(s.now, mod)
	inDl := strings.Contains(lower(p), sepS+"downloads"+sepS)
	add := func(cat, label, safety, action, note string) {
		it := newItem(cat, label, p, size, 1, safety, action, note)
		it.Mod = mod.Unix()
		l.items = append(l.items, it)
	}
	switch {
	case lname == "thumbs.db":
		l.addAgg("thumbs", "temp", "Miniaturas antigas (Thumbs.db) — "+driveOf(p), "seguro",
			"Cache de miniaturas deixado em pastas. O Windows recria se precisar.", p, size, 1)
	case ext == ".tmp":
		if age > 7 {
			l.addAgg("tmp", "temp", "Arquivos .tmp antigos — "+driveOf(p), "provavel",
				"Arquivos temporários com mais de 7 dias espalhados pelo disco.", p, size, 1)
		}
	case ext == ".dmp" || ext == ".mdmp":
		add("dumps", name, "seguro", "delete", "Despejo de memória criado quando um programa travou. Só serve para diagnóstico.")
	case partialExt[ext]:
		if age > 3 {
			add("downloads", name, "provavel", "delete", fmt.Sprintf("Download que não terminou (parado há %d dias).", age))
		}
	case inDl && installerExt[ext] && age > 30:
		add("downloads", name, "provavel", "recycle", fmt.Sprintf("Instalador baixado há %d dias. Se o programa já está instalado, você não precisa mais dele.", age))
	case inDl && archiveExt[ext] && age > 30 && size >= 10*MB:
		add("downloads", name, "revisar", "recycle", fmt.Sprintf("Arquivo compactado/imagem baixado há %d dias. Confira se já extraiu o que precisava.", age))
	case ext == ".log" && size >= 20*MB:
		add("logs", name, "provavel", "delete", "Arquivo de log grande. Logs só servem para diagnóstico.")
	default:
		if s.dups && dupExt[ext] {
			l.dups = append(l.dups, fileRec{p, size, mod})
		}
		if size >= s.largeMin {
			l.large = append(l.large, fileRec{p, size, mod})
		}
	}
}

// ---------------------------------------------------------------- duplicates

func hashFile(p string, size int64, partial bool, cancel *atomic.Bool, progress *atomic.Int64) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if partial {
		const chunk = 64 * 1024
		if _, err := io.CopyN(h, f, chunk); err != nil && err != io.EOF {
			return "", err
		}
		if size > 2*chunk {
			if _, err := f.Seek(-chunk, io.SeekEnd); err != nil {
				return "", err
			}
			if _, err := io.CopyN(h, f, chunk); err != nil && err != io.EOF {
				return "", err
			}
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	buf := make([]byte, 1<<20)
	for {
		if cancel.Load() {
			return "", fmt.Errorf("cancelado")
		}
		n, err := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			progress.Add(int64(n))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Scanner) findDups() {
	s.setPhase("Procurando arquivos duplicados")
	bySize := map[int64][]fileRec{}
	for _, r := range s.dupC {
		if !s.claimed[lower(r.path)] {
			bySize[r.size] = append(bySize[r.size], r)
		}
	}
	var groups [][]fileRec
	var total int64
	for size, g := range bySize {
		if len(g) > 1 {
			groups = append(groups, g)
			total += size * int64(len(g))
		}
	}
	s.hashTotal.Store(total)
	jobs := make(chan []fileRec)
	var mu sync.Mutex
	var found [][]fileRec
	var wg sync.WaitGroup
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for g := range jobs {
				if s.cancel.Load() {
					continue
				}
				res := s.dupGroup(g)
				if len(res) > 0 {
					mu.Lock()
					found = append(found, res...)
					mu.Unlock()
				}
			}
		}()
	}
	for _, g := range groups {
		jobs <- g
	}
	close(jobs)
	wg.Wait()

	gid := 0
	for _, g := range found {
		gid++
		sort.SliceStable(g, func(i, j int) bool { return keeperScore(g[i]) < keeperScore(g[j]) })
		keep := g[0]
		for _, r := range g[1:] {
			it := newItem("duplicates", filepath.Base(r.path), r.path, r.size, 1, "revisar", "recycle",
				"Cópia idêntica de: "+keep.path)
			it.Group = gid
			it.Mod = r.mod.Unix()
			s.items = append(s.items, it)
			s.claimed[lower(r.path)] = true
		}
		s.claimed[lower(keep.path)] = true
	}
}

// keeperScore: lower = better candidate to keep.
func keeperScore(r fileRec) string {
	lp := lower(r.path)
	bad := 0
	if strings.Contains(lp, sepS+"downloads"+sepS) {
		bad += 2
	}
	b := lower(filepath.Base(r.path))
	if strings.Contains(b, "(1)") || strings.Contains(b, "(2)") || strings.Contains(b, "copy") ||
		strings.Contains(b, "cópia") || strings.Contains(b, "copia") || strings.Contains(b, " - copy") {
		bad++
	}
	return fmt.Sprintf("%d|%020d|%06d", bad, r.mod.Unix(), len(r.path))
}

func (s *Scanner) dupGroup(g []fileRec) [][]fileRec {
	// drop hard links to the same file
	var uniq []fileRec
	var infos []os.FileInfo
	for _, r := range g {
		fi, err := os.Stat(r.path)
		if err != nil {
			s.hashDone.Add(r.size)
			continue
		}
		dup := false
		for _, o := range infos {
			if os.SameFile(o, fi) {
				dup = true
				break
			}
		}
		if dup {
			s.hashDone.Add(r.size)
			continue
		}
		infos = append(infos, fi)
		uniq = append(uniq, r)
	}
	if len(uniq) < 2 {
		for _, r := range uniq {
			s.hashDone.Add(r.size)
		}
		return nil
	}
	part := map[string][]fileRec{}
	for _, r := range uniq {
		h, err := hashFile(r.path, r.size, true, &s.cancel, &s.hashDone)
		if err != nil {
			s.hashDone.Add(r.size)
			continue
		}
		part[h] = append(part[h], r)
	}
	var out [][]fileRec
	for _, pg := range part {
		if len(pg) < 2 {
			s.hashDone.Add(pg[0].size)
			continue
		}
		full := map[string][]fileRec{}
		for _, r := range pg {
			s.setCurrent(r.path)
			h, err := hashFile(r.path, r.size, false, &s.cancel, &s.hashDone)
			if err != nil {
				continue
			}
			full[h] = append(full[h], r)
		}
		for _, fg := range full {
			if len(fg) > 1 {
				out = append(out, fg)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------- large files

func (s *Scanner) findLarge() {
	sort.Slice(s.largeC, func(i, j int) bool { return s.largeC[i].size > s.largeC[j].size })
	count := 0
	for _, r := range s.largeC {
		if count >= 300 {
			break
		}
		if s.claimed[lower(r.path)] {
			continue
		}
		ext := lower(filepath.Ext(r.path))
		note := "Arquivo grande. Confira se ainda precisa dele."
		switch {
		case vmExt[ext]:
			note = "Disco de máquina virtual. Apagar destrói a máquina virtual e tudo que há nela."
		case ext == ".iso" || ext == ".img":
			note = "Imagem de disco. Se já instalou ou gravou, talvez não precise mais."
		case videoExt[ext]:
			note = "Vídeo grande."
		case archiveExt[ext]:
			note = "Arquivo compactado grande. Confira se já extraiu o conteúdo."
		case ext == ".bak" || ext == ".old":
			note = "Arquivo de backup antigo."
		}
		note += fmt.Sprintf(" Última alteração há %d dias.", days(s.now, r.mod))
		it := newItem("large", filepath.Base(r.path), r.path, r.size, 1, "revisar", "recycle", note)
		it.Mod = r.mod.Unix()
		s.items = append(s.items, it)
		count++
	}
}

// ---------------------------------------------------------------- overview

func buildOverview(acc *driveAcc) *DriveOverview {
	children := map[string][]string{}
	for k := range acc.tree {
		parent := filepath.Dir(k)
		children[parent] = append(children[parent], k)
	}
	var build func(parent string, depth int) []*TreeNode
	build = func(parent string, depth int) []*TreeNode {
		var nodes []*TreeNode
		for _, k := range children[parent] {
			sz := acc.tree[k]
			if sz < 50*MB {
				continue
			}
			nodes = append(nodes, &TreeNode{Name: filepath.Base(k), Path: k, Size: sz, File: acc.files[k]})
		}
		sort.Slice(nodes, func(i, j int) bool { return nodes[i].Size > nodes[j].Size })
		if len(nodes) > 25 {
			nodes = nodes[:25]
		}
		if depth < 4 {
			for _, n := range nodes {
				if !n.File {
					n.Children = build(n.Path, depth+1)
				}
			}
		}
		return nodes
	}
	root := filepath.Clean(acc.root)
	return &DriveOverview{Drive: acc.drive, Counted: acc.counted, Files: acc.nfiles, Nodes: build(root, 1)}
}

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type CleanFail struct {
	Label string `json:"label"`
	Msg   string `json:"msg"`
}

type CleanState struct {
	mu       sync.Mutex
	Total    int
	Done     int
	Current  string
	Freed    int64
	Moved    int64
	Failed   []CleanFail
	Finished bool
}

func (a *App) startClean(w http.ResponseWriter, ids []int, recycle bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != "done" || a.res == nil {
		http.Error(w, "Nada para limpar no momento.", http.StatusConflict)
		return
	}
	var items []*Item
	for _, id := range ids {
		if it := a.findItem(id); it != nil && !it.Done && it.Action != "tool" {
			items = append(items, it)
		}
	}
	if len(items) == 0 {
		http.Error(w, "Nenhum item selecionado.", http.StatusBadRequest)
		return
	}
	c := &CleanState{Total: len(items)}
	a.clean = c
	a.state = "cleaning"
	go func() {
		for _, it := range items {
			c.mu.Lock()
			c.Current = it.Label
			c.mu.Unlock()
			freed, moved, fail := cleanItem(it, recycle)
			c.mu.Lock()
			c.Freed += freed
			c.Moved += moved
			if fail != "" {
				c.Failed = append(c.Failed, CleanFail{Label: it.Label, Msg: fail})
			}
			c.Done++
			c.mu.Unlock()
		}
		a.refreshRecycle()
		c.mu.Lock()
		c.Finished = true
		c.Current = ""
		c.mu.Unlock()
		a.mu.Lock()
		a.state = "done"
		a.mu.Unlock()
	}()
	writeJSON(w, map[string]any{"ok": true})
}

// refreshRecycle updates the recycle bin entries after a clean (files may have been moved there).
func (a *App) refreshRecycle() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.res == nil {
		return
	}
	for _, ov := range a.res.Overview {
		root := ov.Drive.Root
		size, n, ok := recycleBinSize(root)
		if !ok {
			continue
		}
		var it *Item
		for _, x := range a.res.Items {
			if x.Action == "emptybin" && x.Path == root {
				it = x
			}
		}
		if it == nil {
			if size <= 0 {
				continue
			}
			it = &Item{ID: a.nextID, Cat: "recycle", Label: "Lixeira (" + strings.TrimSuffix(root, sepS) + ")",
				Path: root, Paths: []string{root}, Safety: "seguro", Action: "emptybin"}
			a.nextID++
			a.res.Items = append([]*Item{it}, a.res.Items...)
		}
		it.Size = size
		it.Files = n
		it.Note = fmt.Sprintf("%d item(ns) que você já apagou e ainda ocupam espaço.", n)
		it.Done = size <= 0
	}
}

func sizeOf(p string) int64 {
	s, _ := dirSize(p)
	return s
}

func cleanItem(it *Item, recycle bool) (freed, moved int64, fail string) {
	errCount := 0
	var firstErr error
	note := func(err error) {
		if err != nil {
			errCount++
			if firstErr == nil {
				firstErr = err
			}
			log.Printf("limpeza %q: %v", it.Label, err)
		}
	}
	before := it.Size
	switch it.Action {
	case "clear":
		for _, p := range it.Paths {
			entries, err := os.ReadDir(p)
			if err != nil {
				note(err)
				continue
			}
			for _, e := range entries {
				note(forceRemoveAll(filepath.Join(p, e.Name())))
			}
		}
	case "delete":
		for _, p := range it.Paths {
			note(forceRemoveAll(p))
		}
	case "recycle":
		for _, p := range it.Paths {
			if recycle {
				note(moveToRecycle(p))
			} else {
				note(forceRemoveAll(p))
			}
		}
	case "emptybin":
		note(emptyRecycleBin(it.Path))
	}

	var remaining int64
	if it.Action == "emptybin" {
		if s, _, ok := recycleBinSize(it.Path); ok {
			remaining = s
		}
	} else {
		for _, p := range it.Paths {
			remaining += sizeOf(p)
		}
	}
	gone := before - remaining
	if gone < 0 {
		gone = 0
	}
	if it.Action == "recycle" && recycle {
		moved = gone
	} else {
		freed = gone
	}
	it.Size = remaining
	if remaining < minItemSize {
		it.Done = true
	}
	if errCount > 0 {
		if it.Done {
			return freed, moved, ""
		}
		msg := friendlyErr(firstErr)
		if errCount > 1 {
			fail = fmt.Sprintf("%d arquivo(s) não puderam ser removidos (%s).", errCount, msg)
		} else {
			fail = "Não foi possível remover tudo (" + msg + ")."
		}
	}
	return freed, moved, fail
}

func friendlyErr(err error) string {
	if err == nil {
		return "erro desconhecido"
	}
	s := lower(err.Error())
	switch {
	case errors.Is(err, fs.ErrPermission) || strings.Contains(s, "access is denied") || strings.Contains(s, "acesso negado"):
		return "sem permissão — tente como administrador"
	case strings.Contains(s, "being used") || strings.Contains(s, "sendo usado") || strings.Contains(s, "sharing violation"):
		return "arquivo em uso — feche o programa e tente de novo"
	case strings.Contains(s, "protegido"):
		return "local protegido"
	}
	return err.Error()
}

// isDangerous refuses paths that must never be removed as a whole.
func isDangerous(p string) bool {
	c := lower(filepath.Clean(p))
	if len(c) <= 3 || c == lower(filepath.VolumeName(c))+sepS || c == "/" {
		return true
	}
	for _, name := range []string{"WINDIR", "SystemRoot", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "ProgramData",
		"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "HOME", "TEMP", "TMP", "PUBLIC"} {
		v := os.Getenv(name)
		if v == "" {
			continue
		}
		for _, x := range []string{v, longPath(v)} {
			if c == lower(filepath.Clean(x)) {
				return true
			}
		}
		if name == "USERPROFILE" || name == "HOME" {
			if c == lower(filepath.Dir(filepath.Clean(v))) {
				return true
			}
		}
	}
	return false
}

func forceRemoveAll(p string) error {
	if isDangerous(p) {
		return fmt.Errorf("local protegido")
	}
	err := os.RemoveAll(p)
	if err == nil {
		return nil
	}
	// Clear read-only attributes and retry.
	_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, e error) error {
		if e == nil {
			if d.IsDir() {
				_ = os.Chmod(q, 0o777)
			} else {
				_ = os.Chmod(q, 0o666)
			}
		}
		return nil
	})
	return os.RemoveAll(p)
}

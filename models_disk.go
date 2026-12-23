// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Models pulled with "ollama pull" while a *different* Ollama server was running
// (e.g. "ollama serve" started by hand as a normal user) end up in that user's
// ~/.ollama/models, which the systemd service cannot see. These helpers find such
// directories and copy the models into the service's directory.

type DiskModelDir struct {
	Path      string   `json:"path"`
	Owner     string   `json:"owner"`
	IsService bool     `json:"is_service"`
	Models    []string `json:"models"`
	SizeBytes int64    `json:"size_bytes"`
}

type OllamaProc struct {
	PID       int    `json:"pid"`
	User      string `json:"user"`
	Cmd       string `json:"cmd"`
	ModelsDir string `json:"models_dir"`
	Host      string `json:"host"`
}

type DiskScan struct {
	ServiceDir string         `json:"service_dir"`
	Dirs       []DiskModelDir `json:"dirs"`
	Procs      []OllamaProc   `json:"procs"`
}

const defaultServiceModels = "/usr/share/ollama/.ollama/models"

func serviceModelsDir() string {
	for _, l := range strings.Split(readFile(overridePath), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, `Environment="OLLAMA_MODELS=`) {
			return strings.TrimSuffix(strings.TrimPrefix(l, `Environment="OLLAMA_MODELS=`), `"`)
		}
	}
	return defaultServiceModels
}

func fileOwner(p string) string {
	st, err := os.Stat(p)
	if err != nil {
		return ""
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		if u, err := user.LookupId(strconv.Itoa(int(s.Uid))); err == nil {
			return u.Username
		}
		return strconv.Itoa(int(s.Uid))
	}
	return ""
}

// listManifestModels turns manifests{,-v2}/<host>/<ns>/<model>/<tag> into model names.
func listManifestModels(dir string) []string {
	seen := map[string]bool{}
	var out []string
	for _, sub := range []string{"manifests", "manifests-v2"} {
		root := filepath.Join(dir, sub)
		filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			parts := strings.Split(rel, string(os.PathSeparator))
			if len(parts) != 4 {
				return nil
			}
			host := strings.NewReplacer("%3A", ":", "%3a", ":").Replace(parts[0])
			ns, model, tag := parts[1], parts[2], parts[3]
			name := ""
			if host == "registry.ollama.ai" || host == "ollama.com" {
				if ns == "library" {
					name = model
				} else {
					name = ns + "/" + model
				}
			} else {
				name = host + "/" + ns + "/" + model
			}
			name += ":" + tag
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

func hasManifests(dir string) bool {
	for _, sub := range []string{"manifests", "manifests-v2"} {
		if st, err := os.Stat(filepath.Join(dir, sub)); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

func dirSize(dir string) int64 {
	var n int64
	filepath.Walk(filepath.Join(dir, "blobs"), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			n += info.Size()
		}
		return nil
	})
	return n
}

func scanOllamaProcs() []OllamaProc {
	var out []OllamaProc
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmd := strings.ReplaceAll(strings.TrimRight(readFile(fmt.Sprintf("/proc/%d/cmdline", pid)), "\x00"), "\x00", " ")
		f := strings.Fields(cmd)
		if len(f) < 2 || filepath.Base(f[0]) != "ollama" || f[1] != "serve" {
			continue
		}
		p := OllamaProc{PID: pid, Cmd: cmd, User: fileOwner(fmt.Sprintf("/proc/%d", pid))}
		home := ""
		for _, kv := range strings.Split(readFile(fmt.Sprintf("/proc/%d/environ", pid)), "\x00") {
			switch {
			case strings.HasPrefix(kv, "OLLAMA_MODELS="):
				p.ModelsDir = strings.TrimPrefix(kv, "OLLAMA_MODELS=")
			case strings.HasPrefix(kv, "OLLAMA_HOST="):
				p.Host = strings.TrimPrefix(kv, "OLLAMA_HOST=")
			case strings.HasPrefix(kv, "HOME="):
				home = strings.TrimPrefix(kv, "HOME=")
			}
		}
		if p.ModelsDir == "" && home != "" {
			p.ModelsDir = filepath.Join(home, ".ollama/models")
		}
		out = append(out, p)
	}
	return out
}

func scanModelDirs() DiskScan {
	sc := DiskScan{ServiceDir: serviceModelsDir(), Procs: scanOllamaProcs(), Dirs: []DiskModelDir{}}
	if sc.Procs == nil {
		sc.Procs = []OllamaProc{}
	}
	cands := []string{sc.ServiceDir, defaultServiceModels, "/root/.ollama/models", "/var/snap/ollama/common/models"}
	homes, _ := filepath.Glob("/home/*/.ollama/models")
	cands = append(cands, homes...)
	for _, p := range sc.Procs {
		if p.ModelsDir != "" {
			cands = append(cands, p.ModelsDir)
		}
	}
	seen := map[string]bool{}
	for _, c := range cands {
		c = filepath.Clean(c)
		real, err := filepath.EvalSymlinks(c)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		if !hasManifests(real) && c != sc.ServiceDir {
			continue
		}
		svcReal, _ := filepath.EvalSymlinks(sc.ServiceDir)
		d := DiskModelDir{Path: c, Owner: fileOwner(real), IsService: real == svcReal, Models: listManifestModels(real), SizeBytes: dirSize(real)}
		if d.Models == nil {
			d.Models = []string{}
		}
		sc.Dirs = append(sc.Dirs, d)
	}
	return sc
}

func helperScanModels() error {
	return json.NewEncoder(os.Stdout).Encode(scanModelDirs())
}

// helperImportModels copies blobs and manifests from src into the service dir (hard links when possible).
func helperImportModels(src string) error {
	sc := scanModelDirs()
	ok := false
	for _, d := range sc.Dirs {
		if d.Path == filepath.Clean(src) && !d.IsService {
			ok = true
		}
	}
	if !ok {
		return errors.New("只能从扫描到的模型目录导入: " + src)
	}
	dst := sc.ServiceDir
	u, err := user.Lookup("ollama")
	if err != nil {
		return errors.New("找不到 ollama 系统用户，Ollama 服务可能不是用官方脚本安装的")
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	srcReal, _ := filepath.EvalSymlinks(src)
	copied, linked, skipped := 0, 0, 0
	for _, sub := range []string{"blobs", "manifests", "manifests-v2", "metadata"} {
		root := filepath.Join(srcReal, sub)
		err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(srcReal, p)
			target := filepath.Join(dst, rel)
			if info.IsDir() {
				if err := os.MkdirAll(target, 0o755); err != nil {
					return err
				}
				os.Chown(target, uid, gid)
				return nil
			}
			if _, err := os.Lstat(target); err == nil {
				skipped++
				return nil
			}
			if info.Mode()&os.ModeSymlink != 0 {
				// manifests-v2 entries are relative symlinks into blobs/
				link, err := os.Readlink(p)
				if err != nil || filepath.IsAbs(link) || !filepath.IsLocal(filepath.Join(filepath.Dir(rel), link)) {
					return nil
				}
				if err := os.Symlink(link, target); err != nil {
					return fmt.Errorf("创建链接 %s 失败: %w", rel, err)
				}
				os.Lchown(target, uid, gid)
				linked++
				return nil
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			if err := os.Link(p, target); err == nil {
				// a hard link shares the inode with the original: keep its owner, just make sure it is readable
				os.Chmod(target, info.Mode().Perm()|0o444)
				linked++
				return nil
			}
			if err := copyFile(p, target); err != nil {
				return fmt.Errorf("复制 %s 失败: %w", rel, err)
			}
			copied++
			fmt.Println("已复制", rel)
			os.Chown(target, uid, gid)
			return nil
		})
		if err != nil {
			return err
		}
	}
	fmt.Printf("完成：硬链接 %d 个，复制 %d 个，已存在跳过 %d 个\n", linked, copied, skipped)
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".odk-tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

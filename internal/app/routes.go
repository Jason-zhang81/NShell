package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"nshell/internal/config"
	"nshell/internal/keys"
	"nshell/internal/secret"
	"nshell/internal/serialx"
	"nshell/internal/session"
	"nshell/internal/sshx"
	"nshell/internal/xshimport"
)

// registerRoutes installs all HTTP handlers.
func (a *App) registerRoutes(mux *http.ServeMux, webFS http.FileSystem) {
	// ---- meta ----
	mux.HandleFunc("/api/meta", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"version":     a.Version,
			"dataDir":     a.DataDir,
			"logDir":      a.LogDir,
			"knownHosts":  a.KnownHostsPath,
			"xshDirs":     xshimport.DefaultSessionsDirs(),
			"shells":      availableShells(),
			"settings":    a.Config.Get(),
			"groups":      a.Sessions.Groups(),
			"compress":    true,
			"platform":    "windows",
		})
	})

	// ---- settings ----
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, a.Config.Get())
		case http.MethodPut, http.MethodPost:
			var s config.Settings
			if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
				fail(w, 400, "参数错误: %v", err)
				return
			}
			if err := a.Config.Save(s); err != nil {
				fail(w, 500, "保存设置失败: %v", err)
				return
			}
			writeJSON(w, 200, a.Config.Get())
		default:
			fail(w, 405, "方法不允许")
		}
	})

	// ---- sessions CRUD ----
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			list := a.Sessions.List()
			for i := range list {
				list[i] = sanitizeForUI(list[i])
			}
			writeJSON(w, 200, map[string]any{
				"sessions": list,
				"tree":     sanitizeTree(a.Sessions.Tree()),
				"groups":   a.Sessions.Groups(),
			})
		case http.MethodPost:
			var in session.Session
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				fail(w, 400, "参数错误: %v", err)
				return
			}
			in.HasPassword, in.HasPassphrase = false, false
			in.ClearPassword, in.ClearPassphrase = false, false
			if err := sealSession(&in); err != nil {
				fail(w, 500, "加密凭据失败: %v", err)
				return
			}
			out, err := a.Sessions.Add(in)
			if err != nil {
				fail(w, 400, "%v", err)
				return
			}
			writeJSON(w, 200, sanitizeForUI(out))
		default:
			fail(w, 405, "方法不允许")
		}
	})

	mux.HandleFunc("/api/sessions/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/sessions/")

		// PATCH /api/sessions/{id}/pin  {"pinned": true}
		if strings.HasSuffix(path, "/pin") {
			id := strings.TrimSuffix(path, "/pin")
			if r.Method != http.MethodPatch && r.Method != http.MethodPost {
				fail(w, 405, "方法不允许")
				return
			}
			var body struct {
				Pinned bool `json:"pinned"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				fail(w, 400, "参数错误: %v", err)
				return
			}
			cur, ok := a.Sessions.Get(id)
			if !ok {
				fail(w, 404, "会话不存在")
				return
			}
			cur.Pinned = body.Pinned
			out, err := a.Sessions.Update(cur)
			if err != nil {
				fail(w, 500, "%v", err)
				return
			}
			writeJSON(w, 200, out)
			return
		}

		id := path
		if id == "" || strings.Contains(id, "/") {
			fail(w, 404, "无效的会话 ID")
			return
		}
		switch r.Method {
		case http.MethodGet:
			s, ok := a.Sessions.Get(id)
			if !ok {
				fail(w, 404, "会话不存在")
				return
			}
			writeJSON(w, 200, sanitizeForUI(s))
		case http.MethodPut:
			var in session.Session
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				fail(w, 400, "参数错误: %v", err)
				return
			}
			in.ID = id
			old, ok := a.Sessions.Get(id)
			if !ok {
				fail(w, 404, "会话不存在")
				return
			}
			// Preserve sealed secrets when the client left them blank, and clear
			// them when the editor explicitly asked to forget the password.
			switch {
			case in.ClearPassword:
				in.Password = ""
			case in.Password == "":
				in.Password = old.Password
			}
			switch {
			case in.ClearPassphrase:
				in.Passphrase = ""
			case in.Passphrase == "":
				in.Passphrase = old.Passphrase
			}
			in.HasPassword, in.HasPassphrase = false, false
			in.ClearPassword, in.ClearPassphrase = false, false
			if err := sealSession(&in); err != nil {
				fail(w, 500, "加密凭据失败: %v", err)
				return
			}
			out, err := a.Sessions.Update(in)
			if err != nil {
				fail(w, 400, "%v", err)
				return
			}
			writeJSON(w, 200, sanitizeForUI(out))
		case http.MethodDelete:
			if err := a.Sessions.Delete(id); err != nil {
				fail(w, 400, "%v", err)
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			fail(w, 405, "方法不允许")
		}
	})

	// ---- groups ----
	mux.HandleFunc("/api/groups", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, a.Sessions.Groups())
	})

	// ---- .xsh import ----
	mux.HandleFunc("/api/import/xsh/preview", func(w http.ResponseWriter, r *http.Request) {
		dir := r.URL.Query().Get("dir")
		if dir == "" {
			dirs := xshimport.DefaultSessionsDirs()
			if len(dirs) == 0 {
				fail(w, 400, "未找到 Xshell 会话目录，请手动指定")
				return
			}
			dir = dirs[0]
		}
		res, err := xshimport.ImportDir(dir)
		if err != nil {
			fail(w, 400, "%v", err)
			return
		}
		// Trim absolute paths out of the preview payload; the client only
		// needs names and groups.
		type previewItem struct {
			Name        string `json:"name"`
			Group       string `json:"group"`
			Host        string `json:"host"`
			Port        int    `json:"port"`
			Username    string `json:"username"`
			Protocol    string `json:"protocol"`
			Description string `json:"description"`
			Warnings    []string `json:"warnings,omitempty"`
		}
		items := make([]previewItem, 0, len(res.Sessions))
		for _, p := range res.Sessions {
			items = append(items, previewItem{
				Name: p.Name, Group: p.Group, Host: p.Session.Host,
				Port: p.Session.Port, Username: p.Session.Username,
				Protocol: string(p.Session.Protocol), Description: p.Description,
				Warnings: p.Warnings,
			})
		}
		writeJSON(w, 200, map[string]any{
			"dir":     dir,
			"total":   len(items),
			"items":   items,
			"skipped": res.Skipped,
		})
	})

	mux.HandleFunc("/api/import/xsh", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var req struct {
			Dir   string `json:"dir"`
			Items []struct {
				Name  string `json:"name"`
				Group string `json:"group"`
				Host  string `json:"host"`
				Port  int    `json:"port"`
			} `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		if req.Dir == "" {
			dirs := xshimport.DefaultSessionsDirs()
			if len(dirs) == 0 {
				fail(w, 400, "未指定目录")
				return
			}
			req.Dir = dirs[0]
		}
		res, err := xshimport.ImportDir(req.Dir)
		if err != nil {
			fail(w, 400, "%v", err)
			return
		}
		// When the client sends a selection, keep only those entries.
		keep := map[string]bool{}
		for _, it := range req.Items {
			keep[it.Host+"|"+strconv.Itoa(it.Port)+"|"+it.Group+"|"+it.Name] = true
		}
		var toAdd []session.Session
		for _, p := range res.Sessions {
			key := p.Session.Host + "|" + strconv.Itoa(p.Session.Port) + "|" + p.Group + "|" + p.Name
			if len(keep) > 0 && !keep[key] {
				continue
			}
			toAdd = append(toAdd, p.Session)
		}
		added, skipped, err := a.Sessions.AddMany(toAdd)
		if err != nil {
			fail(w, 500, "保存会话失败: %v", err)
			return
		}
		// Remember the directory for next time.
		cfg := a.Config.Get()
		cfg.LastXshDir = req.Dir
		_ = a.Config.Save(cfg)

		writeJSON(w, 200, map[string]any{
			"added":   added,
			"skipped": skipped,
			"total":   len(res.Sessions),
		})
	})

	// ---- import / export JSON ----
	mux.HandleFunc("/api/sessions/export", func(w http.ResponseWriter, r *http.Request) {
		// Strip sealed secrets from exports so a shared file doesn't leak
		// credentials that only decrypt on this machine anyway.
		list := a.Sessions.List()
		for i := range list {
			list[i].Password = ""
			list[i].Passphrase = ""
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="nshell-sessions.json"`)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"version": 1, "sessions": list})
	})

	mux.HandleFunc("/api/sessions/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var f struct {
			Version  int               `json:"version"`
			Sessions []session.Session `json:"sessions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
			fail(w, 400, "JSON 解析失败: %v", err)
			return
		}
		added, skipped, err := a.Sessions.AddMany(f.Sessions)
		if err != nil {
			fail(w, 500, "%v", err)
			return
		}
		writeJSON(w, 200, map[string]any{"added": added, "skipped": skipped})
	})

	// ---- host key probe / trust (needed for unattended connections such as
	// port-forward-only sessions) ----
	mux.HandleFunc("/api/hostkey/probe", func(w http.ResponseWriter, r *http.Request) {
		host := r.URL.Query().Get("host")
		port, _ := strconv.Atoi(r.URL.Query().Get("port"))
		if host == "" {
			fail(w, 400, "缺少 host 参数")
			return
		}
		key, err := sshx.ProbeHostKey(host, port, 10*time.Second)
		if err != nil {
			fail(w, 400, "%v", err)
			return
		}
		addr := host + ":" + strconv.Itoa(func() int {
			if port == 0 {
				return 22
			}
			return port
		}())
		writeJSON(w, 200, map[string]any{
			"host":        addr,
			"keyType":     key.Type(),
			"fingerprint": ssh.FingerprintSHA256(key),
			"known":       sshx.HasHostKey(a.KnownHostsPath, host, port),
		})
	})

	mux.HandleFunc("/api/hostkey/trust", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var body struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		if body.Host == "" {
			fail(w, 400, "缺少 host")
			return
		}
		key, err := sshx.ProbeHostKey(body.Host, body.Port, 10*time.Second)
		if err != nil {
			fail(w, 400, "%v", err)
			return
		}
		if err := sshx.SaveHostKey(a.KnownHostsPath, body.Host, body.Port, key); err != nil {
			fail(w, 500, "写入 known_hosts 失败: %v", err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":          true,
			"fingerprint": ssh.FingerprintSHA256(key),
		})
	})

	// ---- known hosts ----
	mux.HandleFunc("/api/knownhosts", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, map[string]any{"entries": sshx.ListKnownHosts(a.KnownHostsPath)})
		case http.MethodDelete:
			addr := r.URL.Query().Get("addr")
			if err := sshx.RemoveKnownHost(a.KnownHostsPath, addr); err != nil {
				fail(w, 500, "%v", err)
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			fail(w, 405, "方法不允许")
		}
	})

	// ---- keys ----
	mux.HandleFunc("/api/keys", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			dir := r.URL.Query().Get("dir")
			if dir == "" {
				dir = keys.DefaultDir()
			}
			writeJSON(w, 200, map[string]any{
				"dir":  dir,
				"keys": keys.ListDir(dir),
			})
		case http.MethodPost:
			var opt keys.GenerateOptions
			if err := json.NewDecoder(r.Body).Decode(&opt); err != nil {
				fail(w, 400, "参数错误: %v", err)
				return
			}
			if opt.Dir == "" {
				opt.Dir = keys.DefaultDir()
			}
			info, err := keys.Generate(opt)
			if err != nil {
				fail(w, 400, "%v", err)
				return
			}
			writeJSON(w, 200, info)
		default:
			fail(w, 405, "方法不允许")
		}
	})

	// ---- live tabs ----
	mux.HandleFunc("/api/tabs", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		list := make([]map[string]any, 0, len(a.tabs))
		for _, t := range a.tabs {
			list = append(list, map[string]any{
				"id": t.ID, "title": t.Title, "protocol": t.Proto,
				"created": t.Created, "forwards": t.forwards,
				"pendingPrompt": a.pendingPromptKind(t.ID),
			})
		}
		a.mu.Unlock()
		sort.Slice(list, func(i, j int) bool {
			return list[i]["created"].(time.Time).Before(list[j]["created"].(time.Time))
		})
		writeJSON(w, 200, list)
	})

	// ---- prompt state ----
	// Lets the quick-command bar know whether a tab is waiting for a secret,
	// so typed input is routed to the prompt instead of being sent to the
	// remote shell.
	mux.HandleFunc("/api/prompt/state", func(w http.ResponseWriter, r *http.Request) {
		tabID := r.URL.Query().Get("tabId")
		writeJSON(w, 200, map[string]any{
			"tabId": tabID,
			"kind":  a.pendingPromptKind(tabID),
			"open":  a.pendingPromptKind(tabID) != "",
		})
	})

	// ---- serial ports ----
	mux.HandleFunc("/api/serialports", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ports": serialx.ListPorts()})
	})

	// ---- browse local filesystem for key picking ----
	mux.HandleFunc("/api/fs/list", func(w http.ResponseWriter, r *http.Request) {
		dir, err := resolveBrowsePath(r.URL.Query().Get("dir"), a.DataDir)
		if err != nil {
			fail(w, 403, "%v", err)
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			fail(w, 400, "%v", err)
			return
		}
		type item struct {
			Name  string `json:"name"`
			Path  string `json:"path"`
			IsDir bool   `json:"isDir"`
		}
		items := make([]item, 0, len(entries))
		for _, e := range entries {
			items = append(items, item{Name: e.Name(), Path: filepath.Join(dir, e.Name()), IsDir: e.IsDir()})
		}
		writeJSON(w, 200, map[string]any{"dir": dir, "items": items})
	})

	// ---- static UI is registered by StartServer (it rewrites asset URLs) ----

	// ---- terminal websockets ----
	a.registerWS(mux)
}

// sanitizeForUI replaces sealed secrets with a boolean flag. The client never
// needs the ciphertext, but it does need to know whether a password is on file
// (to show "已保存" and to keep the field untouched on save).
func sanitizeForUI(s session.Session) session.Session {
	if strings.HasPrefix(s.Password, "dpapi:") {
		s.Password = ""
		s.HasPassword = true
	}
	if strings.HasPrefix(s.Passphrase, "dpapi:") {
		s.Passphrase = ""
		s.HasPassphrase = true
	}
	return s
}

// sanitizeTree hides sealed secrets from every session inside a tree.
func sanitizeTree(n *session.TreeNode) *session.TreeNode {
	if n == nil {
		return nil
	}
	if n.Session != nil {
		cp := sanitizeForUI(*n.Session)
		n.Session = &cp
	}
	for _, c := range n.Children {
		sanitizeTree(c)
	}
	return n
}

// sealSession encrypts plaintext credentials in place.
func sealSession(s *session.Session) error {
	if s.Password != "" && !strings.HasPrefix(s.Password, "dpapi:") {
		sealed, err := secret.Seal(s.Password)
		if err != nil {
			return err
		}
		s.Password = sealed
	}
	if s.Passphrase != "" && !strings.HasPrefix(s.Passphrase, "dpapi:") {
		sealed, err := secret.Seal(s.Passphrase)
		if err != nil {
			return err
		}
		s.Passphrase = sealed
	}
	return nil
}

// openSessionSecrets returns plaintext credentials for dialing.
func openSessionSecrets(s *session.Session) (password, passphrase string, err error) {
	password, err = secret.Open(s.Password)
	if err != nil {
		return "", "", fmt.Errorf("解密密码失败: %w", err)
	}
	passphrase, err = secret.Open(s.Passphrase)
	if err != nil {
		return "", "", fmt.Errorf("解密私钥口令失败: %w", err)
	}
	return password, passphrase, nil
}

var _ = context.Background

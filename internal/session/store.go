// Package session persists connection profiles as a single JSON file inside
// the portable data directory.
package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Store is a concurrency-safe session repository backed by sessions.json.
type Store struct {
	mu    sync.RWMutex
	path  string
	items map[string]*Session
}

type fileFormat struct {
	Version  int        `json:"version"`
	Sessions []*Session `json:"sessions"`
}

// NewStore loads (or initialises) the store at dir/sessions.json.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "sessions.json"), items: map[string]*Session{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var f fileFormat
	if err := json.Unmarshal(raw, &f); err != nil {
		// Keep the broken file so the user can recover it manually, then
		// continue with an empty store instead of refusing to start.
		backup := s.path + ".broken-" + time.Now().Format("20060102-150405")
		_ = os.Rename(s.path, backup)
		return fmt.Errorf("sessions.json 解析失败，已备份为 %s: %w", filepath.Base(backup), err)
	}
	for _, it := range f.Sessions {
		if it == nil || it.ID == "" {
			continue
		}
		it.Normalize()
		s.items[it.ID] = it
	}
	return nil
}

func (s *Store) saveLocked() error {
	list := make([]*Session, 0, len(s.items))
	for _, it := range s.items {
		// UI-only flags must never reach the file; they are rebuilt from the
		// sealed values on every read.
		cp := *it
		cp.HasPassword, cp.HasPassphrase = false, false
		cp.ClearPassword, cp.ClearPassphrase = false, false
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Group != list[j].Group {
			return list[i].Group < list[j].Group
		}
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
	raw, err := json.MarshalIndent(fileFormat{Version: 1, Sessions: list}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// newID returns a short random identifier.
func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("s%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// List returns copies of all sessions sorted by group then name.
func (s *Store) List() []Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Session, 0, len(s.items))
	for _, it := range s.items {
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		// Mirror the tree ordering: pinned, then most recent, then count.
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if !out[i].LastUsedAt.Equal(out[j].LastUsedAt) {
			return out[i].LastUsedAt.After(out[j].LastUsedAt)
		}
		if out[i].UseCount != out[j].UseCount {
			return out[i].UseCount > out[j].UseCount
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// Get returns a copy of one session.
func (s *Store) Get(id string) (Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.items[id]
	if !ok {
		return Session{}, false
	}
	return *it, true
}

// Add stores a new session, assigning an ID and timestamps.
func (s *Store) Add(in Session) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(in.Name) == "" {
		return Session{}, errors.New("会话名称不能为空")
	}
	in.ID = newID()
	now := time.Now()
	in.CreatedAt, in.UpdatedAt = now, now
	in.Normalize()
	cp := in
	s.items[in.ID] = &cp
	if err := s.saveLocked(); err != nil {
		delete(s.items, in.ID)
		return Session{}, err
	}
	return in, nil
}

// Update replaces an existing session.
func (s *Store) Update(in Session) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.items[in.ID]
	if !ok {
		return Session{}, errors.New("会话不存在")
	}
	if strings.TrimSpace(in.Name) == "" {
		return Session{}, errors.New("会话名称不能为空")
	}
	in.UpdatedAt = time.Now()
	in.CreatedAt = old.CreatedAt
	in.Normalize()
	cp := in
	s.items[in.ID] = &cp
	if err := s.saveLocked(); err != nil {
		s.items[in.ID] = old
		return Session{}, err
	}
	return in, nil
}

// Delete removes a session by ID.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.items[id]
	if !ok {
		return errors.New("会话不存在")
	}
	delete(s.items, id)
	if err := s.saveLocked(); err != nil {
		s.items[id] = old
		return err
	}
	return nil
}

// DeleteBySource removes all sessions imported from a given .xsh root.
func (s *Store) DeleteBySource(root string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	backup := map[string]*Session{}
	for id, it := range s.items {
		if strings.HasPrefix(it.XshSource, root) {
			backup[id] = it
			delete(s.items, id)
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		for id, it := range backup {
			s.items[id] = it
		}
		return 0, err
	}
	return n, nil
}

// dedupKey identifies a session by what the user actually sees: its group,
// name, and destination. Xshell keeps separate session trees per version, so
// the same logical host often exists as two .xsh files with different paths.
// Keying on the visible identity keeps repeated imports from stacking copies.
func dedupKey(it *Session) string {
	return strings.ToLower(it.Group) + "\x00" +
		strings.ToLower(it.Name) + "\x00" +
		it.Host + "\x00" + strconv.Itoa(it.Port) + "\x00" + it.Username
}

// AddMany inserts parsed sessions in one write. A session is skipped when its
// source path was already imported OR when an existing session has the same
// visible identity (group + name + destination), which is how duplicates
// between Xshell versions are collapsed.
func (s *Store) AddMany(in []Session) (added int, skipped int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	knownSrc := map[string]bool{}
	knownKey := map[string]bool{}
	for _, it := range s.items {
		if it.XshSource != "" {
			knownSrc[it.XshSource] = true
		}
		knownKey[dedupKey(it)] = true
	}
	now := time.Now()
	var created []string
	for _, it := range in {
		it.Normalize()
		if it.XshSource != "" && knownSrc[it.XshSource] {
			skipped++
			continue
		}
		key := dedupKey(&it)
		if knownKey[key] {
			skipped++
			continue
		}
		it.ID = newID()
		it.CreatedAt, it.UpdatedAt = now, now
		cp := it
		s.items[it.ID] = &cp
		created = append(created, it.ID)
		if it.XshSource != "" {
			knownSrc[it.XshSource] = true
		}
		knownKey[key] = true
		added++
	}
	if added == 0 {
		return 0, skipped, nil
	}
	if err := s.saveLocked(); err != nil {
		for _, id := range created {
			delete(s.items, id)
		}
		return 0, 0, err
	}
	return added, skipped, nil
}

// Touch records that a session was just used. It updates the timestamp and
// counter in memory and persists in the background-safe way (one write), so
// the tree can order by recency without the caller having to build a whole
// Session value.
func (s *Store) Touch(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[id]
	if !ok {
		return errors.New("会话不存在")
	}
	it.LastUsedAt = time.Now()
	it.UseCount++
	return s.saveLocked()
}

// Groups returns the distinct group paths sorted alphabetically.
func (s *Store) Groups() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	set := map[string]bool{}
	for _, it := range s.items {
		for i := 1; i <= len(it.GroupPath()); i++ {
			set[strings.Join(it.GroupPath()[:i], "/")] = true
		}
	}
	out := make([]string, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// Tree builds a folder tree from saved sessions.
// RecentGroupName is the virtual folder that mirrors the most recently used
// sessions at the top of the tree. Sessions still live in their real group;
// this folder is an extra view so frequently used hosts are one click away.
const RecentGroupName = "最近使用"

// recentLimit caps how many entries the virtual folder shows.
const recentLimit = 10

func (s *Store) Tree() *TreeNode {
	root := &TreeNode{Name: "会话", Path: "", Folder: true}
	index := map[string]*TreeNode{"": root}

	var ensure func(path string) *TreeNode
	ensure = func(path string) *TreeNode {
		if n, ok := index[path]; ok {
			return n
		}
		parentPath, name := "", path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			parentPath, name = path[:i], path[i+1:]
		}
		parent := ensure(parentPath)
		n := &TreeNode{Name: name, Path: path, Folder: true}
		parent.Children = append(parent.Children, n)
		index[path] = n
		return n
	}

	all := s.List()
	var recent []Session
	for _, it := range all {
		it := it
		gp := strings.Join(it.GroupPath(), "/")
		parent := ensure(gp)
		parent.Children = append(parent.Children, &TreeNode{
			Name:    it.Name,
			Path:    gp,
			Folder:  false,
			Session: &it,
		})
		if !it.LastUsedAt.IsZero() {
			recent = append(recent, it)
		}
	}

	// Build the virtual "recently used" folder from the newest N sessions.
	sort.Slice(recent, func(i, j int) bool {
		if !recent[i].LastUsedAt.Equal(recent[j].LastUsedAt) {
			return recent[i].LastUsedAt.After(recent[j].LastUsedAt)
		}
		return recent[i].UseCount > recent[j].UseCount
	})
	if len(recent) > recentLimit {
		recent = recent[:recentLimit]
	}
	if len(recent) > 0 {
		folder := &TreeNode{
			Name:     RecentGroupName,
			Path:     RecentGroupName,
			Folder:   true,
			Virtual:  true,
			Children: make([]*TreeNode, 0, len(recent)),
		}
		for i := range recent {
			cp := recent[i]
			folder.Children = append(folder.Children, &TreeNode{
				Name:    cp.Name,
				Path:    strings.Join(cp.GroupPath(), "/"),
				Folder:  false,
				Session: &cp,
			})
		}
		// Insert at the very top so it is the first thing the user sees.
		root.Children = append([]*TreeNode{folder}, root.Children...)
	}

	sortTree(root)
	return root
}

// pinnedLastGroups are folder names that should always sort to the bottom of
// their parent. "疑似失效" holds sessions that were unreachable at probe time,
// so they belong out of the way rather than mixed in with live servers.
var pinnedLastGroups = map[string]bool{
	"疑似失效": true,
}

// pinnedFirstGroups always sort to the top of their parent.
var pinnedFirstGroups = map[string]bool{
	RecentGroupName: true,
}

// groupRank returns a sort rank for a folder name: 0 normally, 1 when the
// folder is meant to sit at the end.
func groupRank(name string) int {
	if pinnedLastGroups[name] {
		return 1
	}
	return 0
}

func sortTree(n *TreeNode) {
	sort.SliceStable(n.Children, func(i, j int) bool {
		a, b := n.Children[i], n.Children[j]
		if a.Folder != b.Folder {
			return a.Folder // folders before leaves
		}
		// Virtual folders such as "最近使用" always come first.
		if a.Folder && b.Folder {
			fa, fb := pinnedFirstGroups[a.Name], pinnedFirstGroups[b.Name]
			if fa != fb {
				return fa
			}
		}
		// Pinned groups go last among siblings, whatever their name.
		if ra, rb := groupRank(a.Name), groupRank(b.Name); ra != rb {
			return ra < rb
		}
		// Among sessions: manual pins first, then most recently used, then
		// most frequently used, then name.
		if !a.Folder && !b.Folder && a.Session != nil && b.Session != nil {
			pa, pb := a.Session, b.Session
			if pa.Pinned != pb.Pinned {
				return pa.Pinned
			}
			if !pa.LastUsedAt.Equal(pb.LastUsedAt) {
				return pa.LastUsedAt.After(pb.LastUsedAt)
			}
			if pa.UseCount != pb.UseCount {
				return pa.UseCount > pb.UseCount
			}
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	for _, c := range n.Children {
		if c.Folder {
			sortTree(c)
		}
	}
}

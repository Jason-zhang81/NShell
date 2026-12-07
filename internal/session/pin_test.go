package session

import (
	"testing"
	"time"
)

// TestPinnedSessionsSortFirst verifies pinned sessions float above ordinary
// ones inside the same group, which is how frequently used hosts stay handy.
func TestPinnedSessionsSortFirst(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, pinned bool) {
		s, err := st.Add(Session{
			Name: name, Group: "g", Protocol: ProtoSSH,
			Host: "10.0.0.1", Username: "u", AuthType: AuthPassword,
		})
		if err != nil {
			t.Fatal(err)
		}
		if pinned {
			s.Pinned = true
			if _, err := st.Update(s); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("aaa-first-alphabetically", false)
	mk("zzz-pinned", true)
	mk("mmm-normal", false)

	tree := st.Tree()
	var group *TreeNode
	for _, c := range tree.Children {
		if c.Folder && c.Name == "g" {
			group = c
		}
	}
	if group == nil {
		t.Fatal("分组 g 未找到")
	}
	if len(group.Children) != 3 {
		t.Fatalf("应有 3 个会话，实际 %d", len(group.Children))
	}
	if group.Children[0].Name != "zzz-pinned" {
		names := make([]string, 0, len(group.Children))
		for _, c := range group.Children {
			names = append(names, c.Name)
		}
		t.Fatalf("置顶会话应排第一，实际顺序: %v", names)
	}
	if !group.Children[0].Session.Pinned {
		t.Error("首项应带 Pinned 标记")
	}
}

// TestRecentlyUsedSortsFirst verifies the automatic ordering: without any
// manual pinning, the session used most recently appears above older ones.
func TestRecentlyUsedSortsFirst(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	add := func(name string) string {
		s, err := st.Add(Session{
			Name: name, Group: "g", Protocol: ProtoSSH,
			Host: "10.0.0.1", Username: "u", AuthType: AuthPassword,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	add("aaa-oldest")
	idB := add("mmm-middle")
	idC := add("zzz-newest")

	// Touch B then C; C is the most recent.
	if err := st.Touch(idB); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := st.Touch(idC); err != nil {
		t.Fatal(err)
	}

	tree := st.Tree()
	var group *TreeNode
	for _, c := range tree.Children {
		if c.Folder && c.Name == "g" {
			group = c
		}
	}
	if group == nil || len(group.Children) != 3 {
		t.Fatalf("分组结构异常: %d", len(group.Children))
	}
	if group.Children[0].Name != "zzz-newest" {
		names := make([]string, 0, 3)
		for _, c := range group.Children {
			names = append(names, c.Name)
		}
		t.Fatalf("最近使用的会话应排第一，实际: %v", names)
	}
	if group.Children[1].Name != "mmm-middle" {
		t.Errorf("第二项应为次近使用的会话，实际 %s", group.Children[1].Name)
	}
}

// TestPinnedBeatsRecent confirms an explicit pin still wins over recency.
func TestPinnedBeatsRecent(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := st.Add(Session{
		Name: "pinned-one", Group: "g", Protocol: ProtoSSH,
		Host: "10.0.0.1", Username: "u", AuthType: AuthPassword, Pinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	recent, err := st.Add(Session{
		Name: "recent-one", Group: "g", Protocol: ProtoSSH,
		Host: "10.0.0.2", Username: "u", AuthType: AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = pinned
	_ = st.Touch(recent.ID)

	tree := st.Tree()
	var group *TreeNode
	for _, c := range tree.Children {
		if c.Folder && c.Name == "g" {
			group = c
		}
	}
	if group.Children[0].Name != "pinned-one" {
		t.Errorf("手动置顶应优先于最近使用，实际首项 %s", group.Children[0].Name)
	}
}

// TestTouchIncrementsCount verifies the counter used as a tie-breaker.
func TestTouchIncrementsCount(t *testing.T) {
	st, _ := NewStore(t.TempDir())
	s, _ := st.Add(Session{
		Name: "x", Group: "g", Protocol: ProtoSSH,
		Host: "h", Username: "u", AuthType: AuthPassword,
	})
	for i := 1; i <= 3; i++ {
		if err := st.Touch(s.ID); err != nil {
			t.Fatal(err)
		}
		got, _ := st.Get(s.ID)
		if got.UseCount != i {
			t.Fatalf("第 %d 次使用后计数应为 %d，实际 %d", i, i, got.UseCount)
		}
		if got.LastUsedAt.IsZero() {
			t.Fatal("LastUsedAt 未更新")
		}
	}
}

// TestRecentVirtualFolder verifies the "最近使用" folder appears first, holds
// only used sessions, and points at the same session IDs as the real groups.
func TestRecentVirtualFolder(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, group string) string {
		s, err := st.Add(Session{
			Name: name, Group: group, Protocol: ProtoSSH,
			Host: "10.0.0.1", Username: "u", AuthType: AuthPassword,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	unusedID := add("never-used", "生产")
	usedID := add("used-once", "测试")

	if err := st.Touch(usedID); err != nil {
		t.Fatal(err)
	}
	_ = unusedID

	tree := st.Tree()
	if len(tree.Children) == 0 {
		t.Fatal("树为空")
	}
	first := tree.Children[0]
	if !first.Virtual || first.Name != RecentGroupName {
		names := make([]string, 0, len(tree.Children))
		for _, c := range tree.Children {
			names = append(names, c.Name)
		}
		t.Fatalf("“最近使用”应是首项，实际顺序: %v", names)
	}
	if !first.Folder {
		t.Error("应是文件夹")
	}
	if len(first.Children) != 1 {
		t.Fatalf("只有用过的会话应出现，实际 %d 项", len(first.Children))
	}
	if first.Children[0].Name != "used-once" {
		t.Errorf("应包含 used-once，实际 %s", first.Children[0].Name)
	}
	if first.Children[0].Session.ID != usedID {
		t.Error("会话 ID 应指向真实会话")
	}

	// The session must still exist in its real group.
	var realHas bool
	for _, c := range tree.Children {
		if c.Folder && c.Name == "测试" {
			for _, leaf := range c.Children {
				if leaf.Name == "used-once" {
					realHas = true
				}
			}
		}
	}
	if !realHas {
		t.Error("原分组中应仍保留该会话")
	}
}

// TestRecentFolderCappedAtLimit ensures the virtual folder never grows large.
func TestRecentFolderCappedAtLimit(t *testing.T) {
	st, _ := NewStore(t.TempDir())
	ids := make([]string, 0, recentLimit+5)
	for i := 0; i < recentLimit+5; i++ {
		s, err := st.Add(Session{
			Name: "s" + string(rune('a'+i)), Group: "g", Protocol: ProtoSSH,
			Host: "10.0.0.1", Username: "u", AuthType: AuthPassword,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	for _, id := range ids {
		_ = st.Touch(id)
		time.Sleep(2 * time.Millisecond)
	}
	tree := st.Tree()
	var recent *TreeNode
	for _, c := range tree.Children {
		if c.Virtual {
			recent = c
		}
	}
	if recent == nil {
		t.Fatal("未生成“最近使用”分组")
	}
	if len(recent.Children) != recentLimit {
		t.Errorf("应限制为 %d 项，实际 %d", recentLimit, len(recent.Children))
	}
}

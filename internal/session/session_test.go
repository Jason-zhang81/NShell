package session

import (
	"testing"
)

func TestStoreCRUD(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	s, err := st.Add(Session{
		Name: "web-01", Group: "生产/上海", Protocol: ProtoSSH,
		Host: "10.0.0.1", Username: "root", AuthType: AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID == "" {
		t.Fatal("未生成 ID")
	}
	// Defaults must be applied.
	if s.Port != 22 {
		t.Errorf("默认端口应为 22，得到 %d", s.Port)
	}
	if s.TerminalType != "xterm-256color" {
		t.Errorf("默认终端类型不对: %s", s.TerminalType)
	}

	s.Name = "web-02"
	upd, err := st.Update(s)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != "web-02" {
		t.Errorf("更新未生效: %s", upd.Name)
	}
	if !upd.CreatedAt.Equal(s.CreatedAt) {
		t.Errorf("CreatedAt 不应改变")
	}

	// Persistence: a new store must see the same data.
	st2, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := st2.Get(s.ID)
	if !ok || got.Name != "web-02" {
		t.Fatalf("重新加载后数据丢失: %+v", got)
	}

	if err := st2.Delete(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := st2.Get(s.ID); ok {
		t.Fatal("删除后仍能取到")
	}
}

func TestStoreRejectsEmptyName(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Add(Session{Host: "h"}); err == nil {
		t.Fatal("空名称应被拒绝")
	}
}

func TestTreeBuildsHierarchy(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	must := func(group, name string) {
		if _, err := st.Add(Session{
			Name: name, Group: group, Protocol: ProtoSSH,
			Host: "h", Username: "u", AuthType: AuthPassword,
		}); err != nil {
			t.Fatal(err)
		}
	}
	must("生产/上海", "a")
	must("生产/上海", "b")
	must("生产/北京", "c")
	must("", "root-session")

	tree := st.Tree()
	if len(tree.Children) == 0 {
		t.Fatal("树为空")
	}
	// Folders must sort before leaves at each level.
	var production *TreeNode
	var rootLeaf *TreeNode
	for _, c := range tree.Children {
		if c.Folder && c.Name == "生产" {
			production = c
		}
		if !c.Folder && c.Name == "root-session" {
			rootLeaf = c
		}
	}
	if production == nil {
		t.Fatal("未找到“生产”分组")
	}
	if rootLeaf == nil {
		t.Fatal("未找到根级会话")
	}
	// Root ordering: folder first.
	if tree.Children[0].Folder != true {
		t.Errorf("文件夹应排在会话前")
	}
	if len(production.Children) != 2 {
		t.Errorf("生产下应有上海/北京两个子分组，实际 %d", len(production.Children))
	}
	var shanghai *TreeNode
	for _, c := range production.Children {
		if c.Name == "上海" {
			shanghai = c
		}
	}
	if shanghai == nil || len(shanghai.Children) != 2 {
		t.Fatalf("上海分组应有 2 个会话，实际 %v", shanghai)
	}
}

func TestAddManyIdempotent(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	batch := []Session{
		{Name: "a", Host: "h1", Username: "u", Protocol: ProtoSSH, XshSource: `C:\s\a.xsh`},
		{Name: "b", Host: "h2", Username: "u", Protocol: ProtoSSH, XshSource: `C:\s\b.xsh`},
	}
	added, skipped, err := st.AddMany(batch)
	if err != nil {
		t.Fatal(err)
	}
	if added != 2 || skipped != 0 {
		t.Fatalf("首次导入应新增 2 个，得到 added=%d skipped=%d", added, skipped)
	}
	// Re-importing the same files must be a no-op.
	added, skipped, err = st.AddMany(batch)
	if err != nil {
		t.Fatal(err)
	}
	if added != 0 || skipped != 2 {
		t.Fatalf("重复导入应全部跳过，得到 added=%d skipped=%d", added, skipped)
	}
	if len(st.List()) != 2 {
		t.Errorf("总数应为 2，实际 %d", len(st.List()))
	}
}

func TestAddManyDedupesAcrossXshellVersions(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The same logical host imported from two Xshell versions: different
	// source paths, identical visible identity.
	batch := []Session{
		{Name: "host-a", Group: "CDH", Host: "192.0.2.10", Port: 22,
			Username: "root", Protocol: ProtoSSH, XshSource: `C:\NetSarang\Xshell\Sessions\CDH\host-a.xsh`},
		{Name: "host-a", Group: "CDH", Host: "192.0.2.10", Port: 22,
			Username: "root", Protocol: ProtoSSH, XshSource: `C:\NetSarang Computer\6\Xshell\Sessions\CDH\host-a.xsh`},
	}
	added, skipped, err := st.AddMany(batch)
	if err != nil {
		t.Fatal(err)
	}
	if added != 1 || skipped != 1 {
		t.Fatalf("跨版本重复应只导入 1 个，得到 added=%d skipped=%d", added, skipped)
	}
	if len(st.List()) != 1 {
		t.Errorf("库中应只有 1 个会话，实际 %d", len(st.List()))
	}
}

func TestAddManyKeepsDifferentHostsInSameGroup(t *testing.T) {
	st, _ := NewStore(t.TempDir())
	batch := []Session{
		{Name: "a", Group: "g", Host: "10.0.0.1", Port: 22, Username: "root", Protocol: ProtoSSH},
		{Name: "b", Group: "g", Host: "10.0.0.2", Port: 22, Username: "root", Protocol: ProtoSSH},
	}
	added, skipped, _ := st.AddMany(batch)
	if added != 2 || skipped != 0 {
		t.Fatalf("不同主机不应去重，added=%d skipped=%d", added, skipped)
	}
}

// TestPinnedGroupSortsLast verifies the "疑似失效" folder always lands at the
// bottom of the tree, so unreachable hosts stay out of the way.
func TestPinnedGroupSortsLast(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(group, name string) {
		if _, err := st.Add(Session{
			Name: name, Group: group, Protocol: ProtoSSH,
			Host: "10.0.0.1", Username: "u", AuthType: AuthPassword,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Names chosen so alphabetical order would put 疑似失效 in the middle.
	mk("开发环境", "a")
	mk("疑似失效", "b")
	mk("tmp", "c")
	mk("集成测试环境", "d")

	tree := st.Tree()
	if len(tree.Children) < 4 {
		t.Fatalf("应有 4 个分组，实际 %d", len(tree.Children))
	}
	last := tree.Children[len(tree.Children)-1]
	if last.Name != "疑似失效" {
		names := make([]string, 0, len(tree.Children))
		for _, c := range tree.Children {
			names = append(names, c.Name)
		}
		t.Fatalf("“疑似失效”应排最后，实际顺序: %v", names)
	}
}

func TestGroupPath(t *testing.T) {
	s := Session{Group: "a/b\\c"}
	got := s.GroupPath()
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("分组路径解析错误: %v", got)
	}
	if len((&Session{Group: ""}).GroupPath()) != 0 {
		t.Error("空分组应返回 nil")
	}
}

func TestNormalizeLocalSession(t *testing.T) {
	s := Session{Protocol: ProtoLocal}
	s.Normalize()
	if s.Name != "本地终端" {
		t.Errorf("本地会话默认名不对: %q", s.Name)
	}
}

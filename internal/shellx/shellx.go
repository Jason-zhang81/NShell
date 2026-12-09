// Package shellx runs a local shell inside a pseudo-console.
//
// On Windows we use github.com/aymanbagabas/go-pty, which wraps ConPTY and
// handles the STARTUPINFOEX/attribute-list plumbing that is easy to get wrong
// by hand. The package also works on Unix via creack/pty.
package shellx

import (
	"fmt"
	"os/exec"
	"sort"
	"sync"

	pty "github.com/aymanbagabas/go-pty"
)

// Shell describes a local shell flavour.
type Shell struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Exe  string   `json:"exe"`
	Args []string `json:"args"`
}

// Available reports which local shells can be launched on this machine.
func Available() []Shell {
	var out []Shell
	add := func(id, name, exe string, args ...string) {
		if path, err := exec.LookPath(exe); err == nil {
			out = append(out, Shell{ID: id, Name: name, Exe: path, Args: args})
		}
	}
	add("pwsh", "PowerShell 7", "pwsh.exe")
	add("powershell", "Windows PowerShell", "powershell.exe", "-NoLogo")
	add("cmd", "命令提示符", "cmd.exe")
	add("wsl", "WSL", "wsl.exe")
	add("bash", "Bash", "bash.exe", "-i", "-l")
	return out
}

// ConPTY is a running shell attached to a pseudo terminal.
type ConPTY struct {
	pty  pty.Pty
	cmd  *pty.Cmd
	once sync.Once
	err  error
}

// Start launches a shell in a new pseudo console.
func Start(exe string, args []string, cols, rows int) (*ConPTY, error) {
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}
	p, err := pty.New()
	if err != nil {
		return nil, fmt.Errorf("创建伪终端失败: %w（需要 Windows 10 1809 及以上）", err)
	}
	// Reversed on purpose: go-pty v0.2.0 swaps width and height internally.
	// See the comment on ConPTY.Resize.
	if err := p.Resize(rows, cols); err != nil {
		p.Close()
		return nil, fmt.Errorf("设置终端大小失败: %w", err)
	}

	cmd := p.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		p.Close()
		return nil, fmt.Errorf("启动 %s 失败: %w", exe, err)
	}
	return &ConPTY{pty: p, cmd: cmd}, nil
}


// Read reads terminal output.
func (c *ConPTY) Read(p []byte) (int, error) { return c.pty.Read(p) }

// Write sends terminal input.
func (c *ConPTY) Write(p []byte) (int, error) { return c.pty.Write(p) }

// Resize changes the pseudo terminal dimensions.
//
// go-pty v0.2.0's ConPTY implementation swaps the axes (it passes
// Coord{X: height, Y: width} to ResizePseudoConsole, where X is the column
// count). Calling its Resize(cols, rows) therefore gave the shell a 32-column
// by 121-row window, which made every long line wrap early. Passing the
// arguments in the reversed order compensates for that bug.
func (c *ConPTY) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	return c.pty.Resize(rows, cols)
}

// Close terminates the shell and releases the terminal.
func (c *ConPTY) Close() error {
	c.once.Do(func() {
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		if c.pty != nil {
			c.err = c.pty.Close()
		}
	})
	return c.err
}

// SortedIDs is a helper for stable test output.
func SortedIDs(shells []Shell) []string {
	ids := make([]string, 0, len(shells))
	for _, s := range shells {
		ids = append(ids, s.ID)
	}
	sort.Strings(ids)
	return ids
}

package main

import (
	_ "embed"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

// skillMD is the agent skill teaching MCP/CLI operation of the panel.
// The canonical copy lives at skills/polaris-panel/SKILL.md in the repo
// (installable by skills tooling); a test keeps the two identical.
//
//go:embed skill.md
var skillMD string

// skillTargets maps an agent name to its user-level skills directory.
func skillTargets() map[string]string {
	home, _ := os.UserHomeDir()
	return map[string]string{
		"claude": filepath.Join(home, ".claude", "skills"),
		"codex":  filepath.Join(home, ".codex", "skills"),
		"agents": filepath.Join(home, ".agents", "skills"),
	}
}

func installSkill(dir string, force bool) (string, error) {
	dst := filepath.Join(dir, "polaris-panel", "SKILL.md")
	if _, err := os.Stat(dst); err == nil && !force {
		return dst, fmt.Errorf("已存在（--force 覆盖）")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return dst, err
	}
	return dst, os.WriteFile(dst, []byte(skillMD), 0o644)
}

func cmdSkill(args []string) int {
	if len(args) > 0 && args[0] == "print" {
		fmt.Print(skillMD)
		return 0
	}
	if len(args) == 0 || args[0] != "install" {
		return fail("用法: polarisctl skill install [--target claude|codex|agents|all] [--dir PATH] [--force] | polarisctl skill print")
	}
	fs := flag.NewFlagSet("skill install", flag.ContinueOnError)
	target := fs.String("target", "all", "claude|codex|agents|all")
	dir := fs.String("dir", "", "自定义 skills 目录")
	force := fs.Bool("force", false, "覆盖已有")
	if fs.Parse(args[1:]) != nil {
		return 2
	}
	var dirs []string
	if *dir != "" {
		dirs = []string{*dir}
	} else {
		targets := skillTargets()
		if *target == "all" {
			for _, name := range []string{"claude", "codex", "agents"} {
				dirs = append(dirs, targets[name])
			}
		} else if d, ok := targets[*target]; ok {
			dirs = []string{d}
		} else {
			return fail("未知 target %q（claude|codex|agents|all）", *target)
		}
	}
	code := 0
	for _, d := range dirs {
		dst, err := installSkill(d, *force)
		if err != nil {
			fmt.Fprintf(os.Stderr, "跳过 %s: %v\n", dst, err)
			continue
		}
		fmt.Println("已安装", dst)
	}
	return code
}

package update

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
)

var knownAgentHostDirs = []string{
	".codex",
	".claude",
	".workbuddy",
	".cursor",
	".trae",
	filepath.Join(".codeium", "windsurf"),
	".copilot",
	filepath.Join(".config", "opencode"),
	".gemini",
}

func (u *Upgrader) installSkills(skillsSrc string) ([]string, string, error) {
	home := strings.TrimSpace(u.HomeDir)
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, "", fmt.Errorf("resolve user home dir: %w", err)
		}
	}

	entries, err := os.ReadDir(skillsSrc)
	if err != nil {
		return nil, "", err
	}

	var skillNames []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(skillsSrc, entry.Name(), "SKILL.md")); err != nil {
			continue
		}
		skillNames = append(skillNames, entry.Name())
	}
	sort.Strings(skillNames)
	if len(skillNames) == 0 {
		return nil, "", nil
	}

	targetParents := u.resolveSkillTargetParents(home)

	if runtime.GOOS == "windows" {
		for _, name := range skillNames {
			srcDir := filepath.Join(skillsSrc, name)
			for _, parent := range targetParents {
				dstDir := filepath.Join(parent, name)
				if err := replaceDirCopy(srcDir, dstDir); err != nil {
					return nil, "", err
				}
			}
		}
		return skillNames, filepath.Join(home, ".agents", "skills"), nil
	}

	storeRoot := filepath.Join(home, ".local", "share", "pinepix", "skills")
	if err := os.MkdirAll(storeRoot, 0o755); err != nil {
		return nil, "", err
	}
	for _, name := range skillNames {
		srcDir := filepath.Join(skillsSrc, name)
		dstDir := filepath.Join(storeRoot, name)
		if err := replaceDirCopy(srcDir, dstDir); err != nil {
			return nil, "", err
		}
		for _, parent := range targetParents {
			if err := linkSkill(dstDir, parent, name); err != nil {
				return nil, "", err
			}
		}
	}
	return skillNames, storeRoot, nil
}

func (u *Upgrader) resolveSkillTargetParents(home string) []string {
	seen := make(map[string]struct{})
	var parents []string
	add := func(dir string) {
		clean := filepath.Clean(dir)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		parents = append(parents, clean)
	}

	add(filepath.Join(home, ".agents", "skills"))
	for _, rel := range knownAgentHostDirs {
		hostRoot := filepath.Join(home, rel)
		if info, err := os.Stat(hostRoot); err == nil && info.IsDir() {
			add(filepath.Join(hostRoot, "skills"))
		}
	}
	if activeHostDir := hostPlatformSkillDir(auth.DetectHostPlatformFromLookup(u.getenv)); activeHostDir != "" {
		add(filepath.Join(home, activeHostDir, "skills"))
	}
	return parents
}

func hostPlatformSkillDir(platform string) string {
	switch platform {
	case "codex":
		return ".codex"
	case "claude_code":
		return ".claude"
	case "workbuddy":
		return ".workbuddy"
	case "cursor":
		return ".cursor"
	case "opencode":
		return filepath.Join(".config", "opencode")
	case "gemini_cli":
		return ".gemini"
	default:
		return ""
	}
}

func replaceDirCopy(srcDir, dstDir string) error {
	return replaceDirCopyWithRename(srcDir, dstDir, os.Rename)
}

func replaceDirCopyWithRename(srcDir, dstDir string, renameFn func(oldpath, newpath string) error) error {
	parent := filepath.Dir(dstDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, ".pinepix-skill-*")
	if err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return err
	}
	if err := copyTree(srcDir, tmpDir); err != nil {
		return err
	}

	hasBackup := false
	bakDir := filepath.Join(parent, fmt.Sprintf(".pinepix-skill-bak-%d-%s", os.Getpid(), randomHex(4)))
	if _, err := os.Lstat(dstDir); err == nil {
		if err := renameFn(dstDir, bakDir); err != nil {
			return fmt.Errorf("backup existing skill directory %s: %w", dstDir, err)
		}
		hasBackup = true
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := renameFn(tmpDir, dstDir); err != nil {
		if hasBackup {
			_ = os.Rename(bakDir, dstDir)
		}
		return fmt.Errorf("install skill directory %s: %w", dstDir, err)
	}
	cleanupTmp = false
	if hasBackup {
		_ = os.RemoveAll(bakDir)
	}
	return nil
}

func copyTree(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		_, err = writeExtractedFile(target, in, maxSkillFileSize, maxSkillFileSize, maxSkillFileSize, info.Mode().Perm())
		return err
	})
}

func linkSkill(srcDir, targetParent, skillName string) error {
	if err := os.MkdirAll(targetParent, 0o755); err != nil {
		return err
	}
	linkPath := filepath.Join(targetParent, skillName)
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(linkPath); err != nil {
				return err
			}
		} else {
			if err := os.RemoveAll(linkPath); err != nil {
				return err
			}
		}
	}
	return os.Symlink(srcDir, linkPath)
}

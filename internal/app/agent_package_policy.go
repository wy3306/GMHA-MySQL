package app

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var agentVersionPattern = regexp.MustCompile(`^[vV]?[0-9]+(\.[0-9]+){1,3}$`)

func ValidateAgentUpload(arch, version, name string, b []byte) error {
	if version == "" {
		version = detectPackageVersion(name)
	}
	if !agentVersionPattern.MatchString(version) {
		return errors.New("Agent 版本格式无效，请填写 Vx.y.z")
	}
	if arch == "" || arch == "未识别" {
		arch = detectPackageArch(name)
	}
	if arch != "x86_64" && arch != "aarch64" {
		return errors.New("请选择正确的 Linux CPU 架构")
	}
	if !looksLikeGMHAAgentBinary(b) {
		return errors.New("请上传 Linux GMHA Agent 二进制文件")
	}
	return validateAgentBinary(b, arch)
}

type AgentInstallDefault struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func (s *PackageService) agentDefaults() (map[string]AgentInstallDefault, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i, e := loadPackageIndex(s.storagePath)
	return i.AgentDefaults, e
}

// Only a fresh installation consults these per-architecture pins. A missing or
// replaced file must not silently switch a new machine to another release.
func (s *UpgradeService) SetAgentDefault(arch, name string) error {
	arch = normalizeComponentArch(arch)
	if arch != "x86_64" && arch != "aarch64" {
		return errors.New("请选择 x86_64 或 aarch64")
	}
	var pin AgentInstallDefault
	if name != "" {
		item, path, e := s.resolvePackage("gmha-agent", name)
		if e != nil {
			return e
		}
		if _, ok := parseComponentVersion(item.Version); !ok || normalizeComponentArch(item.Arch) != arch {
			return errors.New("默认包版本或架构无效")
		}
		data, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if e = checkAgentPackage(item, data); e != nil {
			return e
		}
		pin = AgentInstallDefault{item.Name, item.Version, item.SHA256}
	}
	p := s.packages
	p.mu.Lock()
	defer p.mu.Unlock()
	i, e := loadPackageIndex(p.storagePath)
	if e != nil {
		return e
	}
	if i.AgentDefaults == nil {
		i.AgentDefaults = map[string]AgentInstallDefault{}
	}
	if name == "" {
		delete(i.AgentDefaults, arch)
	} else {
		if i.Items[packageIndexKey("gmha-agent", name)].SHA256 != pin.SHA256 {
			return errors.New("安装包已改变，请刷新")
		}
		i.AgentDefaults[arch] = pin
	}
	return savePackageIndex(p.storagePath, i)
}

func checkAgentPackage(item PackageItem, data []byte) error {
	if !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), item.SHA256) {
		return errors.New("Agent 安装包校验失败")
	}
	if !looksLikeGMHAAgentBinary(data) {
		return errors.New("文件缺少 GMHA Agent 标识")
	}
	return validateAgentBinary(data, item.Arch)
}

func (s *AgentService) installBinary(targetOS, targetArch string) ([]byte, string, error) {
	if s.packages != nil {
		pins, e := s.packages.agentDefaults()
		if e != nil {
			return nil, "", e
		}
		arch := normalizeComponentArch(targetArch)
		if pin, ok := pins[arch]; ok {
			item, e := s.packages.Verify("gmha-agent", pin.Name)
			if e != nil {
				return nil, "", fmt.Errorf("默认包 %s 不可用: %w", pin.Name, e)
			}
			if targetOS != "linux" || normalizeComponentArch(item.Arch) != arch || item.SHA256 != pin.SHA256 || componentVersion(item.Version) != pin.Version {
				return nil, "", errors.New("默认安装包已变化，请重新指定")
			}
			path, e := s.packages.Open("gmha-agent", pin.Name)
			if e != nil {
				return nil, "", e
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return nil, "", e
			}
			if e = checkAgentPackage(item, b); e != nil {
				return nil, "", e
			}
			return b, pin.Version, nil
		}
	}
	return s.latestAgentBinary(targetOS, targetArch)
}

func validateAgentChange(current, target, confirmFrom, confirmTo string, count int) error {
	if !agentVersionPattern.MatchString(target) {
		return errors.New("Agent 目标版本格式无效")
	}
	cmp, ok := compareComponentVersions(current, target)
	if !ok {
		return fmt.Errorf("版本不可比较，当前 %s，目标 %s", current, target)
	}
	if cmp == 0 {
		return fmt.Errorf("已经是目标版本 %s", target)
	}
	if cmp > 0 {
		if count != 1 || componentVersion(current) != confirmFrom || componentVersion(target) != confirmTo {
			return errors.New("降级需逐台确认当前版本和目标版本")
		}
	} else if confirmFrom != "" || confirmTo != "" {
		return errors.New("目标版本关系已变化，请重新确认")
	}
	return nil
}

package spec

import (
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

//go:embed presets/*.json
var presetFS embed.FS

// PresetFiles 返回内嵌预设的原始 JSON（key = 文件名去 .json），供 DB 适配器账本 seed 使用。
func PresetFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	entries, err := fs.ReadDir(presetFS, "presets")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".json")
		raw, err := presetFS.ReadFile("presets/" + e.Name())
		if err != nil {
			return nil, err
		}
		out[key] = raw
	}
	return out, nil
}

// Presets 解析并校验全部出站 spec 预设；任一不合法即整体报错（启动期硬失败，不带病上线）。
// 注意（Plan 017 T5）：ctf2 由 platform/ctf2 + platform/ctf2adapt 的 typed client 专线处理，
// spec 不映射，因此从 Presets() 屏蔽，避免两套并存造成重复建设。
func Presets() ([]*Spec, error) {
	files, err := PresetFiles()
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		if k == "ctf2" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*Spec, 0, len(files))
	for _, key := range keys {
		s, err := Parse(files[key])
		if err != nil {
			return nil, fmt.Errorf("预设 %s 解析失败: %w", key, err)
		}
		if errs := s.Validate(); len(errs) != 0 {
			return nil, fmt.Errorf("预设 %s 校验失败: %v", key, errs)
		}
		out = append(out, s)
	}
	return out, nil
}

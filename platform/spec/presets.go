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

// PresetFiles 返回内嵌预设的原始 JSON（key = 文件名去 .json）。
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
		raw, err := presetFS.ReadFile("presets/" + e.Name())
		if err != nil {
			return nil, err
		}
		out[strings.TrimSuffix(e.Name(), ".json")] = raw
	}
	return out, nil
}

// Presets 解析并校验全部内嵌预设；任一不合法即整体报错（启动期硬失败，不带病上线）。
func Presets() ([]*Spec, error) {
	files, err := PresetFiles()
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(files))
	for k := range files {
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

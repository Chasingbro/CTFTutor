package spec

import "testing"

func TestPresetsAllValid(t *testing.T) {
	presets, err := Presets()
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) < 5 {
		t.Fatalf("预设少于 5 个: %d", len(presets))
	}
	for _, s := range presets {
		for _, cap := range s.CapabilitiesOps {
			_ = cap
		}
		// 证据闸门已由 Validate 覆盖；这里再断言 supported 能力逐条有 evidence。
		for _, cap := range s.CapabilitiesList() {
			if cap == "attachments" {
				continue
			}
			if len([]rune(s.Evidence[cap])) < 20 {
				t.Errorf("预设 %s 的能力 %s 缺 evidence", s.Key, cap)
			}
		}
	}
}

func TestPresetKeysAreUniqueAndStable(t *testing.T) {
	files, err := PresetFiles()
	if err != nil {
		t.Fatal(err)
	}
	for key := range files {
		s, err := Parse(files[key])
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if s.Key != key {
			t.Errorf("文件名 %s 与 spec.key %s 不一致", key, s.Key)
		}
	}
}

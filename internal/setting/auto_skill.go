package setting

import (
	"encoding/json"
	"strings"

	"gopkg.in/yaml.v3"
)

// dataWire avoids recursion when decoding the rest of Data. Resolve the
// spelling in each document before merging settings across layers.
type dataWire Data

func (d *Data) UnmarshalJSON(data []byte) error {
	wire := struct {
		*dataWire
		Canonical json.RawMessage `json:"autoSkill"`
		Legacy    json.RawMessage `json:"selfLearn"`
	}{dataWire: (*dataWire)(d)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	block := wire.Canonical
	if block == nil {
		block = wire.Legacy
	}
	if block != nil {
		return json.Unmarshal(block, &d.AutoSkill)
	}
	return nil
}

func (d *Data) UnmarshalYAML(node *yaml.Node) error {
	if err := node.Decode((*dataWire)(d)); err != nil {
		return err
	}
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return err
	}
	if _, canonical := fields["autoSkill"]; canonical {
		return nil
	}
	if legacy, ok := fields["selfLearn"]; ok {
		return legacy.Decode(&d.AutoSkill)
	}
	return nil
}

// AutoSkillDisabledByEnv reports whether the legacy hard-disable switch is set.
func AutoSkillDisabledByEnv() bool {
	v := Getenv("DISABLE_SELF_LEARN")
	return v == "1" || strings.EqualFold(v, "true")
}

// AutoSkillEnabled reports whether automatic Auto Skill reviews are opted in.
// Absent defaults to false.
func (s *Settings) AutoSkillEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data != nil && s.data.AutoSkillEnabled != nil && *s.data.AutoSkillEnabled
}

func (s AutoSkillPermissions) MarshalYAML() (any, error) {
	return s.wire(), nil
}

func (s *AutoSkillPermissions) UnmarshalYAML(node *yaml.Node) error {
	var wire wireSkills
	if err := node.Decode(&wire); err != nil {
		return err
	}
	s.fromWire(wire)
	return nil
}

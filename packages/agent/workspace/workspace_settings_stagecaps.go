package workspace

import (
	"strconv"
	"strings"

	"terva.sh/terva/packages/agent/config"
	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/i18n"
)

// The Stage group of the settings pane: one enum per writing tool, for the
// stage_output_caps block (TKT-01MAAQ265K). Stage has no settings sheet of its
// own, so the defaults live in the pane both clients already render.
//
// Each item offers the built-in value and a few steps around it. "0" means the
// built-in value, so clearing a key is a choice in the list. A hand-set value
// shows through optionsWithCurrent.

// stageCapPrefix keys every item, as "stage_cap.<tool>", so the setter can find
// the tool without a case per item.
const stageCapPrefix = "stage_cap."

// stageCapItems lists the tools in the order the pane shows them, with the
// built-in value each "0" stands for and the label it carries.
var stageCapItems = []struct {
	tool  writingTool
	label string
	desc  string
}{
	{toolSuggest, i18n.M("Suggest a reply: length"), i18n.M("Room for one drafted line, in output tokens. A card's own line length wins when the draft is that card's line.")},
	{toolSuggestUser, i18n.M("Suggest your line: length"), i18n.M("Room for a draft of your own line, in output tokens. Unset, it uses the Suggest a reply length. A card's line length never applies to your line.")},
	{toolVoice, i18n.M("Voiced line: length"), i18n.M("Room for a line the meta-narrator gives to a cast member, in output tokens. A card's own line length wins.")},
	{toolNextScene, i18n.M("Next scene: length"), i18n.M("Room for the next-scene proposal, in output tokens. On a model that thinks, terva adds the thinking budget on top.")},
	{toolRealize, i18n.M("Realize: length"), i18n.M("Room for the realized World, cast and lore, in output tokens. On a model that thinks, terva adds the thinking budget on top.")},
	{toolDoctor, i18n.M("Doctors: length"), i18n.M("Room for a card, session or World doctor's proposals, in output tokens. On a model that thinks, terva adds the thinking budget on top.")},
}

// stageCapLabel is the untranslated label of the item for key.
func stageCapLabel(key string) string {
	for _, it := range stageCapItems {
		if it.tool.capKey == key {
			return it.label
		}
	}
	return key
}

// stageCapOptions offers half, the built-in, double and four times the
// built-in, within the range a person may set.
//
// A tool that inherits another key labels "0" with the value it inherits now.
func stageCapOptions(t writingTool) []ctrlproto.SettingOption {
	builtin := t.answer
	zero := i18n.T("%d (default)", builtin)
	if t.inherits != "" {
		parent := t
		parent.capKey = ""
		n, _ := answerRoom(parent, "")
		zero = i18n.T("%d (same as %s)", n, i18n.T(stageCapLabel(t.inherits)))
	}
	opts := []ctrlproto.SettingOption{{Value: "0", Label: zero}}
	for _, n := range []int{builtin / 2, builtin * 2, builtin * 4} {
		if validCap(n) {
			opts = append(opts, ctrlproto.SettingOption{Value: strconv.Itoa(n), Label: strconv.Itoa(n)})
		}
	}
	return opts
}

// stageCapSettingItems renders the group's items from the user layer.
func stageCapSettingItems() []ctrlproto.SettingItem {
	var out []ctrlproto.SettingItem
	for _, it := range stageCapItems {
		value := strconv.Itoa(config.StageOutputCap(it.tool.capKey))
		out = append(out, ctrlproto.SettingItem{
			Key: stageCapPrefix + it.tool.capKey, Group: "stage", Label: i18n.T(it.label), Type: "enum",
			Value:       value,
			Options:     optionsWithCurrent(stageCapOptions(it.tool), value),
			Description: i18n.T(it.desc),
			Note:        i18n.T("user config only — applies to the next request"),
			Input:       &ctrlproto.SettingInput{Min: config.MinStageOutputCap, Max: config.MaxStageOutputCap, Unit: i18n.T("tokens")},
		})
	}
	return out
}

// setStageCap applies one item. It reports false when key is not one of the
// group's, so the caller's switch can go on to its other cases.
func setStageCap(key, val string) (bool, error) {
	tool, ok := strings.CutPrefix(key, stageCapPrefix)
	if !ok {
		return false, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil || (n != 0 && !validCap(n)) {
		return true, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("a cap must be from %d to %d tokens, or 0 for the default", config.MinStageOutputCap, config.MaxStageOutputCap))
	}
	known := true
	if err := config.MutateConfig(func(c *config.Config) { known = config.SetStageOutputCap(c, tool, n) }); err != nil {
		return true, ctrlproto.Errorf(ctrlproto.CodeInternal, "save config: %v", err)
	}
	if !known {
		return true, ctrlproto.Errorf(ctrlproto.CodeBadRequest, "%s", i18n.T("unknown setting %q", key))
	}
	return true, nil
}

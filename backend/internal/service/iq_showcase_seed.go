package service

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

// The questions only live on the server: the user page and its bundle must
// not reveal them.
//
//go:embed iq_probe_sample_set.json
var builtinIQProbeSetJSON []byte

// IQShowcaseDefaultPrompt is the first site-wide drawing prompt.
const IQShowcaseDefaultPrompt = `请用一段完整的 SVG 代码绘制一张 400×300 的信息卡片：主题是"一只骑自行车的鹈鹕"，要求有背景、标题文字和插画元素。只输出 SVG 代码本身，从 <svg 开始到 </svg> 结束，不要解释。`

func builtinIQProbeSet() (*IQProbeQuestionSet, []*IQProbeQuestion, error) {
	var data IQProbeSetExport
	if err := json.Unmarshal(builtinIQProbeSetJSON, &data); err != nil {
		return nil, nil, fmt.Errorf("built-in question set: %w", err)
	}
	set, questions, err := parseIQProbeSet(&data)
	if err != nil {
		return nil, nil, fmt.Errorf("built-in question set: %w", err)
	}
	return set, questions, nil
}

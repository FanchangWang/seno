package config

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ByteSize 是配置里的字节数量，写法跟超时一样带单位后缀：
//
//	512      纯数字就是字节，老配置照旧有效
//	512b
//	8k / 8kb
//	4m / 4mb
//	1g / 1gb
//	1.5m     小数也认
//
// 单位按 1024 进制（k = KiB），与代码里处处写的 1<<20 一致。
// 写回配置和 JSON 时统一格式化成 "4MB" 这种短形式，人看着比 4194304 直观。
type ByteSize int64

// sizeUnits 从长后缀到短后缀排列，"4mb" 不能先被 "b" 吃掉。
var sizeUnits = []struct {
	suffix string
	mul    float64
}{
	{"kib", 1 << 10}, {"mib", 1 << 20}, {"gib", 1 << 30},
	{"kb", 1 << 10}, {"mb", 1 << 20}, {"gb", 1 << 30},
	{"k", 1 << 10}, {"m", 1 << 20}, {"g", 1 << 30},
	{"b", 1},
}

func parseByteSize(text string) (ByteSize, error) {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return 0, nil
	}
	mul := 1.0
	for _, u := range sizeUnits {
		if strings.HasSuffix(t, u.suffix) {
			mul = u.mul
			t = strings.TrimSpace(strings.TrimSuffix(t, u.suffix))
			break
		}
	}
	if t == "" {
		return 0, fmt.Errorf("invalid size %q: 只有单位没有数字", text)
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: 需要数字 + 可选单位（b / k / m / g）", text)
	}
	// 先乘再取整，避免 "1.5m" 截成 1048576 少了半兆。
	r := math.Round(v * mul)
	if math.IsNaN(r) || r > float64(math.MaxInt64) || r < float64(math.MinInt64) {
		return 0, fmt.Errorf("invalid size %q: 超出范围", text)
	}
	return ByteSize(r), nil
}

// String 输出最紧凑的整单位写法；不是整倍数时退回裸字节数。
func (s ByteSize) String() string {
	v := int64(s)
	if v == 0 {
		return "0"
	}
	const (
		kib = int64(1) << 10
		mib = int64(1) << 20
		gib = int64(1) << 30
	)
	neg, av := "", v
	if av < 0 {
		neg, av = "-", -av
	}
	switch {
	case av%gib == 0:
		return neg + strconv.FormatInt(av/gib, 10) + "GB"
	case av%mib == 0:
		return neg + strconv.FormatInt(av/mib, 10) + "MB"
	case av%kib == 0:
		return neg + strconv.FormatInt(av/kib, 10) + "KB"
	}
	return strconv.FormatInt(v, 10)
}

// Int64 返回裸字节数，给下游按字节计算的代码用。
func (s ByteSize) Int64() int64 { return int64(s) }

func (s *ByteSize) UnmarshalYAML(n *yaml.Node) error {
	// 老配置里是 4194304 这种 int 节点，新写法是 "4MB" 字符串，两种都要认。
	if n.Tag == "!!int" {
		var i int64
		if err := n.Decode(&i); err != nil {
			return fmt.Errorf("invalid size %q: %w", n.Value, err)
		}
		*s = ByteSize(i)
		return nil
	}
	v, err := parseByteSize(n.Value)
	if err != nil {
		return err
	}
	*s = v
	return nil
}

func (s ByteSize) MarshalYAML() (any, error) { return s.String(), nil }

func (s ByteSize) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

func (s *ByteSize) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var text string
		if err := json.Unmarshal(b, &text); err != nil {
			return err
		}
		v, err := parseByteSize(text)
		if err != nil {
			return err
		}
		*s = v
		return nil
	}
	// 数字形式：先按整数解，失败再按浮点（1.5e6 这种）。
	var i int64
	if err := json.Unmarshal(b, &i); err == nil {
		*s = ByteSize(i)
		return nil
	}
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("invalid size %s", string(b))
	}
	*s = ByteSize(math.Round(f))
	return nil
}

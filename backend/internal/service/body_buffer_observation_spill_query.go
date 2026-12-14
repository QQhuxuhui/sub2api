package service

// 请求体缓冲观测查询里的落盘部分：从分钟快照的 spill 字段取出页面要用的几个数。
// 落盘指标是进程级的，不随分组与入口族筛选变化（与内存一样是全局量）。

// BodyBufferSpillPoint 是一个展示桶（或整个区间）的落盘情况；桶内没有任何带
// 落盘数据的分钟时整个为 nil。
type BodyBufferSpillPoint struct {
	// Released、ReleasedBytes 是原文已写盘并从内存释放的请求数与字节数。
	Released      int64 `json:"released"`
	ReleasedBytes int64 `json:"released_bytes"`
	// Readbacks 是换号前读回的次数；Faults 是读回等本机故障的次数。
	Readbacks int64 `json:"readbacks"`
	Faults    int64 `json:"faults"`
	// LiveBytes 是各分钟末仍留在盘上的原文字节数，即当时省下的内存。
	LiveBytes BodyBufferGauge `json:"live_bytes"`
}

// bodyBufferQuerySpill 是查询用的 spill 字段视图，只解码用得到的部分。
type bodyBufferQuerySpill struct {
	Instant     bool  `json:"instant"`
	LiveBytes   int64 `json:"live_bytes"`
	Integration *struct {
		Released      int64            `json:"released"`
		ReleasedBytes int64            `json:"released_bytes"`
		Readbacks     int64            `json:"readbacks"`
		LocalFaults   map[string]int64 `json:"local_faults"`
	} `json:"integration"`
}

// bodyBufferMinuteSpill 是一个自然分钟合并各实例后的落盘数据。
type bodyBufferMinuteSpill struct {
	released, releasedBytes, readbacks, faults int64
	// liveBytes 只在所有带落盘数据的实例都给出瞬时量时有值。
	liveBytes *float64
}

// mergeBodyBufferSpill 合并一个分钟内各快照的落盘数据；没有任何快照带落盘数据时
// 返回 nil。
func mergeBodyBufferSpill(snaps []bodyBufferQuerySnapshot) *bodyBufferMinuteSpill {
	var out *bodyBufferMinuteSpill
	var live float64
	liveOK := true
	for _, snap := range snaps {
		sp := snap.Spill
		if sp == nil {
			continue
		}
		if out == nil {
			out = &bodyBufferMinuteSpill{}
		}
		if sp.Instant {
			live += float64(sp.LiveBytes)
		} else {
			liveOK = false
		}
		if in := sp.Integration; in != nil {
			out.released += in.Released
			out.releasedBytes += in.ReleasedBytes
			out.readbacks += in.Readbacks
			for _, n := range in.LocalFaults {
				out.faults += n
			}
		}
	}
	if out != nil && liveOK {
		out.liveBytes = &live
	}
	return out
}

type bodyBufferSpillAcc struct {
	has                                        bool
	released, releasedBytes, readbacks, faults int64
	liveBytes                                  bodyBufferGaugeAcc
}

func (a *bodyBufferSpillAcc) add(m *bodyBufferMinuteSpill) {
	if m == nil {
		return
	}
	a.has = true
	a.released += m.released
	a.releasedBytes += m.releasedBytes
	a.readbacks += m.readbacks
	a.faults += m.faults
	a.liveBytes.add(m.liveBytes)
}

func (a *bodyBufferSpillAcc) point() *BodyBufferSpillPoint {
	if !a.has {
		return nil
	}
	return &BodyBufferSpillPoint{
		Released:      a.released,
		ReleasedBytes: a.releasedBytes,
		Readbacks:     a.readbacks,
		Faults:        a.faults,
		LiveBytes:     a.liveBytes.gauge(),
	}
}

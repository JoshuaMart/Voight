package store

import (
	"fmt"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A Plan is a sequence about to run.
type Plan struct {
	Actor       string
	Scheme      string
	Host        string
	Port        int
	Connections []engine.Connection
	// Base is the exchange that this one replays, or 0.
	Base int64
	// As is the identity that the replay was asked as, or empty.
	As string
	// Changed is what the replay changed outside of its address, or empty.
	Changed string
	// Call is the call of an agent that made it, or 0.
	Call int64
	// Templates are the bytes of the sends before the names of secrets were
	// replaced, by connection and step.
	Templates map[[2]int][]byte
	// Hooks are those whose addresses are in the bytes. Connection and Step say where,
	// as places in the plan.
	Hooks []PlannedHook
}

// A PlannedHook is a hook that a step is about to send.
type PlannedHook struct {
	Hook
	Connection, Step int
}

// A StepDetail is what a step was asked to do.
type StepDetail struct {
	Name      string  `json:"name,omitzero"`
	Responses int     `json:"responses,omitzero"`
	Split     []int   `json:"split,omitzero"`
	Millis    float64 `json:"ms,omitzero"` // the gap, the sleep, the timeout, or the time before a release
	// Those of HTTP/2: the end of a request is held back, its body does not wait for
	// the window, and the frames that were written.
	Hold         bool     `json:"hold,omitzero"`
	IgnoreWindow bool     `json:"ignore_window,omitzero"`
	Frames       []string `json:"frames,omitzero"`
}

// A StepFinding is what a step of HTTP/2 found.
type StepFinding struct {
	Unsent   int `json:"unsent,omitzero"`   // bytes of the body that did not leave
	Released int `json:"released,omitzero"` // streams that a release ended
	Early    int `json:"early,omitzero"`    // those of them that were answered before
	Packets  int `json:"packets,omitzero"`  // that their ends take, at least
	Bytes    int `json:"bytes,omitzero"`    // of these ends
}

// maxFrames is how many frames of a step are described.
const maxFrames = 20

func describe(step engine.Step) (kind string, detail StepDetail) {
	millis := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	switch step := step.(type) {
	case engine.Send:
		return "send", StepDetail{Split: step.Split, Millis: millis(step.Gap)}
	case engine.Read:
		return "read", StepDetail{Responses: step.Responses, Millis: millis(step.Timeout)}
	case engine.Sleep:
		return "sleep", StepDetail{Millis: millis(step.Duration)}
	case engine.Signal:
		return "signal", StepDetail{Name: step.Name}
	case engine.Wait:
		return "wait", StepDetail{Name: step.Name, Millis: millis(step.Timeout)}
	case engine.Barrier:
		return "barrier", StepDetail{Name: step.Name, Millis: millis(step.Timeout)}
	case engine.Submit:
		return "request", StepDetail{Hold: step.Hold, IgnoreWindow: step.IgnoreWindow}
	case engine.Release:
		settle := step.Settle
		if settle == 0 {
			settle = engine.DefaultSettle
		}
		return "release", StepDetail{Millis: max(millis(settle), 0)}
	case engine.Frames:
		var detail StepDetail
		for i, f := range step.Frames {
			if i == maxFrames {
				detail.Frames = append(detail.Frames, fmt.Sprintf("%d more", len(step.Frames)-i))
				break
			}
			detail.Frames = append(detail.Frames, fmt.Sprintf("%s on stream %d", engine.FrameTypeName(f.Type), f.Stream))
		}
		return "frames", detail
	}
	return "close", StepDetail{}
}

// saver returns that of the exchanges of a plan, which has no sequence yet.
func (p *Plan) saver() saver {
	return saver{clock: clock{time.Now()}, base: p.Base, actor: p.Actor, scheme: p.Scheme, host: p.Host, port: p.Port}
}

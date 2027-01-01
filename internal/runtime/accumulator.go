package runtime

import "encoding/json"

// maxAccumulatedOutputs bounds the live output window by count. It is a
// multiple of journalOutsCap so the journal's resume snapshot still sees the
// same trailing outputs it did before accumulation was bounded.
const maxAccumulatedOutputs = 1024

// maxAccumulatedBytes bounds the live output window by payload size. Without
// it, 1024 multi-megabyte base64 images can retain several gigabytes for the
// lifetime of one Execute. The journal already applies a byte cap; the live
// ring now does too.
const maxAccumulatedBytes = 32 << 20 // 32 MiB

// Accumulator reproduces jupyter_kernel_client's output_hook exactly
// (docs/02 §3.5): adjacent streams are NOT merged, update_display_data
// replaces matching outputs in place, and clear_output ignores `wait`.
//
// The retained window is bounded by both count and bytes. Eviction drops the
// oldest outputs first; the number dropped is reported by Dropped so callers
// can surface a truncation warning instead of silently losing data.
type Accumulator struct {
	outputs  []Output // logical order is outputs[start:]
	start    int      // index of the oldest retained output
	bytes    int      // estimated payload bytes retained
	dropped  int      // outputs evicted by the count/byte caps
	onOutput func(Output)
}

func NewAccumulator(onOutput func(Output)) *Accumulator {
	return &Accumulator{onOutput: onOutput}
}

// Outputs returns a copy of the retained outputs in insertion order, so
// callers cannot mutate the accumulator's state and never pay for a copy of
// the full history.
func (a *Accumulator) Outputs() []Output {
	if len(a.outputs) == a.start {
		return nil
	}
	out := make([]Output, 0, len(a.outputs)-a.start)
	return append(out, a.outputs[a.start:]...)
}

// Dropped reports how many outputs were evicted by the count or byte caps.
func (a *Accumulator) Dropped() int { return a.dropped }

// Seed initialises the retained window with outputs that were already
// delivered by an earlier (interrupted) Execute, so a resumed execution
// never emits them twice. BE-21: the seeded payload is added to the byte
// accounting — seeding the slice alone left bytes at zero and let the live
// window exceed maxAccumulatedBytes by the whole journal budget. No
// onOutput callback fires: these outputs were delivered once already.
func (a *Accumulator) Seed(outputs []Output) {
	a.outputs = append([]Output(nil), outputs...)
	a.start = 0
	a.bytes = 0
	for _, o := range a.outputs {
		a.bytes += outputBytes(o)
	}
	a.trim()
}

func (a *Accumulator) append(o Output) {
	a.outputs = append(a.outputs, o)
	a.bytes += outputBytes(o)
	a.trim()
	if a.start >= 512 && a.start*2 >= len(a.outputs) {
		a.outputs = append([]Output(nil), a.outputs[a.start:]...)
		a.start = 0
	}
	if a.onOutput != nil {
		a.onOutput(o)
	}
}

// trim evicts oldest outputs until both the count and byte caps hold. At least
// one output is always retained so a single oversized output is not lost.
func (a *Accumulator) trim() {
	for len(a.outputs)-a.start > maxAccumulatedOutputs ||
		(a.bytes > maxAccumulatedBytes && len(a.outputs)-a.start > 1) {
		a.bytes -= outputBytes(a.outputs[a.start])
		a.outputs[a.start] = Output{}
		a.start++
		a.dropped++
	}
}

// outputBytes and valueBytes are shared with journal.go: both caps must agree
// on what "retained bytes" means.

// Feed applies one iopub message. Unknown types are ignored. An error is
// returned only when a known type carries malformed JSON.
func (a *Accumulator) Feed(m *Message) error {
	switch m.Header.MsgType {
	case "execute_result":
		var o Output
		if err := json.Unmarshal(m.Content, &o); err != nil {
			return err
		}
		o.OutputType = "execute_result"
		a.append(o)
	case "stream":
		var o Output
		if err := json.Unmarshal(m.Content, &o); err != nil {
			return err
		}
		o.OutputType = "stream"
		a.append(o)
	case "display_data":
		var o Output
		if err := json.Unmarshal(m.Content, &o); err != nil {
			return err
		}
		o.OutputType = "display_data"
		a.append(o)
	case "error":
		var o Output
		if err := json.Unmarshal(m.Content, &o); err != nil {
			return err
		}
		o.OutputType = "error"
		a.append(o)
	case "clear_output":
		// `wait` is deliberately ignored: upstream clears immediately.
		a.outputs = nil
		a.start = 0
		a.bytes = 0
		// The streaming view is built entirely from onOutput callbacks, so a
		// silent clear would diverge from the final Result. Emit a synthetic
		// control event (it is NOT appended, so Result and retention are
		// unchanged) to tell consumers to clear their view too (gap-report §4.3).
		if a.onOutput != nil {
			a.onOutput(Output{OutputType: "clear_output"})
		}
	case "update_display_data":
		var update struct {
			Data      map[string]any `json:"data"`
			Metadata  map[string]any `json:"metadata"`
			Transient struct {
				DisplayID string `json:"display_id"`
			} `json:"transient"`
		}
		if err := json.Unmarshal(m.Content, &update); err != nil {
			return err
		}
		id := update.Transient.DisplayID
		// BE-22: apply the same list-of-strings joining that
		// Output.UnmarshalJSON applies to every other output, so a streamed
		// update carries the same MIME value shapes as the final Result.
		update.Data = normalizeMIME(update.Data)
		update.Metadata = normalizeMIME(update.Metadata)
		for i := a.start; i < len(a.outputs); i++ {
			if a.outputs[i].Transient != nil && a.outputs[i].Transient.DisplayID == id {
				a.bytes -= valueBytes(a.outputs[i].Data) + valueBytes(a.outputs[i].Metadata)
				a.outputs[i].Data = update.Data
				a.outputs[i].Metadata = update.Metadata
				a.bytes += valueBytes(update.Data) + valueBytes(update.Metadata)
			}
		}
		a.trim()
		// Emit a synthetic delta carrying the new MIME bundle and display id so
		// streaming consumers can apply the same in-place replacement. As with
		// clear_output this event is not appended to the accumulator, leaving
		// the bounded window and the final Result untouched.
		if a.onOutput != nil {
			a.onOutput(Output{
				OutputType: "update_display_data",
				Data:       update.Data,
				Metadata:   update.Metadata,
				Transient:  &Transient{DisplayID: id},
			})
		}
	}
	return nil
}

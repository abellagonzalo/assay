package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"regexp"
	"time"

	starlarktime "go.starlark.net/lib/time"
	"go.starlark.net/starlark"

	"github.com/abellagonzalo/assay/evidence"
)

// flowcode is the short code of a flow id that uids carry: the first 6 hex
// chars of sha256(id).
func flowcode(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:3])
}

// Seed is the seed of a flow's ctx.random in a run, derived from the run id
// and the flow id so that a replay makes the same random choices.
func Seed(runID, flowID string) [32]byte {
	return sha256.Sum256([]byte(runID + "\x00" + flowID))
}

// identity is what a flow derives from the run identity: its uids and
// random choices.
type identity struct {
	runID    string
	flowcode string
	minted   []string // the uids minted so far, in order
	rng      *rand.ChaCha8
}

// newIdentity gives the identity of flow flowID in run runID.
func newIdentity(runID, flowID string) *identity {
	return &identity{runID: runID, flowcode: flowcode(flowID), rng: rand.NewChaCha8(Seed(runID, flowID))}
}

// mint gives the flow's next uid: <prefix>-<run_id>-<flowcode>-<n>.
func (id *identity) mint(prefix string) string {
	uid := fmt.Sprintf("%s-%s-%s-%d", prefix, id.runID, id.flowcode, len(id.minted)+1)
	id.minted = append(id.minted, uid)
	return uid
}

// uidPrefix is what a uid prefix must look like, so that uids stay short
// and safe as DNS labels.
var uidPrefix = regexp.MustCompile(`^[a-z][a-z0-9]{0,11}$`)

// uid implements ctx.uid(prefix): it mints the flow's next uid and records
// it.
func (c *ctxValue) uid(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var prefix string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &prefix); err != nil {
		return nil, err
	}
	if !uidPrefix.MatchString(prefix) {
		return nil, fmt.Errorf("%s: prefix %q must match [a-z][a-z0-9]{0,11}", b.Name(), prefix)
	}
	uid := c.st.identity.mint(prefix)
	c.st.emitWork(thread, evidence.UID, &evidence.UIDData{UID: uid, Prefix: prefix})
	return starlark.String(uid), nil
}

// now returns the wall-clock time and records it.
func (c *ctxValue) now(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	t := time.Now().Round(0).UTC()
	c.st.emitWork(thread, evidence.Clock, &evidence.ClockData{Time: t})
	return starlarktime.Time(t), nil
}

// defaultAlphabet is what ctx.random.string draws from by default: the
// characters safe in any name.
const defaultAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

// randomValue is ctx.random, the flow's seeded source of random choices.
type randomValue struct{ rng *rand.ChaCha8 }

var _ starlark.HasAttrs = (*randomValue)(nil)

func (r *randomValue) String() string        { return "<ctx.random>" }
func (r *randomValue) Type() string          { return "random" }
func (r *randomValue) Freeze()               {}
func (r *randomValue) Truth() starlark.Bool  { return starlark.True }
func (r *randomValue) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: random") }
func (r *randomValue) AttrNames() []string   { return []string{"choice", "int", "shuffle", "string"} }

func (r *randomValue) Attr(name string) (starlark.Value, error) {
	switch name {
	case "choice":
		return starlark.NewBuiltin("ctx.random.choice", r.choice), nil
	case "int":
		return starlark.NewBuiltin("ctx.random.int", r.int), nil
	case "string":
		return starlark.NewBuiltin("ctx.random.string", r.string), nil
	case "shuffle":
		return starlark.NewBuiltin("ctx.random.shuffle", r.shuffle), nil
	}
	return nil, nil
}

// below returns a uniform random number in [0, n), or any uint64 for n = 0
// (the full range). It is written out, rather than taken from math/rand,
// so that a replay gives the same choices whatever the Go version.
func (r *randomValue) below(n uint64) uint64 {
	if n == 0 {
		return r.rng.Uint64()
	}
	threshold := -n % n // 2^64 mod n: reject the low values that bias x % n
	for {
		if x := r.rng.Uint64(); x >= threshold {
			return x % n
		}
	}
}

// choice returns a random element of a non-empty sequence.
func (r *randomValue) choice(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var seq starlark.Indexable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &seq); err != nil {
		return nil, err
	}
	if seq.Len() == 0 {
		return nil, fmt.Errorf("%s: cannot choose from an empty sequence", b.Name())
	}
	return seq.Index(int(r.below(uint64(seq.Len())))), nil
}

// int returns a random integer between lo and hi, both included.
func (r *randomValue) int(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var lo, hi int64
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 2, &lo, &hi); err != nil {
		return nil, err
	}
	if lo > hi {
		return nil, fmt.Errorf("%s: lo (%d) is greater than hi (%d)", b.Name(), lo, hi)
	}
	return starlark.MakeInt64(lo + int64(r.below(uint64(hi-lo)+1))), nil
}

// string returns n random characters drawn from alphabet.
func (r *randomValue) string(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var n int
	alphabet := defaultAlphabet
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "n", &n, "alphabet?", &alphabet); err != nil {
		return nil, err
	}
	if n < 0 {
		return nil, fmt.Errorf("%s: n must not be negative, got %d", b.Name(), n)
	}
	chars := []rune(alphabet)
	if len(chars) == 0 {
		return nil, fmt.Errorf("%s: alphabet must not be empty", b.Name())
	}
	out := make([]rune, n)
	for i := range out {
		out[i] = chars[r.below(uint64(len(chars)))]
	}
	return starlark.String(string(out)), nil
}

// shuffle returns a new list holding the elements of a sequence in random
// order. The sequence itself is left as it is, so frozen values can be
// shuffled too.
func (r *randomValue) shuffle(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var seq starlark.Indexable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &seq); err != nil {
		return nil, err
	}
	elems := make([]starlark.Value, seq.Len())
	for i := range elems {
		elems[i] = seq.Index(i)
	}
	for i := len(elems) - 1; i > 0; i-- {
		j := r.below(uint64(i) + 1)
		elems[i], elems[j] = elems[j], elems[i]
	}
	return starlark.NewList(elems), nil
}

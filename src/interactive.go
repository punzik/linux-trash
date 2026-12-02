package main

// The interactive options of rm: `-i`, `-I`, `-f` and `--interactive[=WHEN]`. Their
// effects are one table (docs/stage2.md §2.3), measured field by field against rm 9.11,
// and the parts of it that are not a plain assignment live here: the answer of
// `--interactive` to a value it does not know, and the list of values it does.
//
// options.apply is where an occurrence of any option lands; this file is what the
// interactive ones do once they are here.

// setInteractive is `--interactive[=WHEN]`. Without a value it means always, the way rm
// writes it (rm.c, the case for the option with no argument): `--interactive` alone and
// `--interactive=always` are the same option.
//
// WHEN is matched against the six names whole — that is the strict rule of X-25, which
// the user chose for long option names and stage 2 extends to option values so that the
// rule is one rule: "write the name out". rm runs the value through argmatch and takes any
// unambiguous prefix, so `--interactive=a` means always there and refuses here. The row in
// §11 and this function changed in the same commit, because before it `--interactive`
// refused outright and there was no behaviour to describe.
//
// The empty value keeps rm's word "ambiguous" even though a strict match has nothing to be
// ambiguous about. An empty string is not an abbreviation of a name — it is the absence of
// one — and choosing our own wording here would buy a second difference from the golden
// record where the strict rule already accounts for the first. The refusal is the same
// block of text either way, and the block is what tells the user what to type.
func (o *options) setInteractive(value string, hasValue bool) error {
	if !hasValue || value == "" {
		if hasValue {
			return newArgmatchError("ambiguous", value, "--interactive", interactiveValues)
		}
		o.interactive = interactiveAlways
		o.promptOnce = false
		o.ignoreMissingFiles = false
		return nil
	}
	switch value {
	case "never", "no", "none":
		// Only the mode: rm's case for RMI_NEVER does not touch ignore_missing_files,
		// which is what keeps `--interactive=never missing` an error and `-f missing`
		// not one (measured; docs/stage2.md §1 п. 1).
		o.interactive = interactiveNever
		o.promptOnce = false
	case "once":
		o.interactive = interactiveDefault
		o.promptOnce = true
		o.ignoreMissingFiles = false
	case "always", "yes":
		o.interactive = interactiveAlways
		o.promptOnce = false
		o.ignoreMissingFiles = false
	default:
		return newArgmatchError("invalid", value, "--interactive", interactiveValues)
	}
	return nil
}

// interactiveValues is the list rm's argmatch prints under a refused WHEN, grouped the way
// argmatch groups them — one line per distinct effect, not one per name. The golden record
// of interactive-bad-when pins these bytes.
var interactiveValues = [][]string{
	{"never", "no", "none"},
	{"once"},
	{"always", "yes"},
}

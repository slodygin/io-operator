/*
Copyright 2026 TODO(lodygin): assign copyright.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// SpeedLimitPattern is the regular expression every SpeedLimit has to match.
// It is exported so tests and CRD consumers can assert against the same source
// of truth instead of duplicating the expression.
//
// The expression deliberately has no capturing groups, so it can be embedded
// directly in the generated CRD and compared against the pattern the API server
// reports back.
const SpeedLimitPattern = `^[1-9][0-9]*(Ki|Mi|Gi|Ti)s$`

// speedLimitRegexp is the compiled form of SpeedLimitPattern. It is the single
// definition of a well formed speed limit: validation, the CRD schema and the
// parser below all agree because they all come from here.
var speedLimitRegexp = regexp.MustCompile(SpeedLimitPattern)

// speedLimitUnits maps the binary (IEC) suffixes accepted in a speed limit
// expression to their multiplier in bytes.
var speedLimitUnits = map[string]int64{
	"Ki": 1 << 10,
	"Mi": 1 << 20,
	"Gi": 1 << 30,
	"Ti": 1 << 40,
}

// SpeedLimit is a throughput cap expressed as an amount of data per second,
// using the binary (IEC) multipliers that Kubernetes quantities use for storage.
// The trailing "s" marks the value as a rate rather than an absolute amount, so
// "1Mis" means one mebibyte per second and not one mebibyte.
//
// Only the binary suffixes Ki, Mi, Gi and Ti are accepted, so a unit is always
// present. Decimal multiples such as "MB/s" are intentionally rejected: storage
// and bandwidth are almost always provisioned in powers of two, and a limit that
// reads as a decimal multiple is a common source of off-by-a-factor-of-ten
// surprises.
//
// The amount must be positive. A limit of zero is not expressible: applying it
// through the block I/O throttle (io.max) would block writes indefinitely and
// hang every workload behind the claim, so it is rejected at admission instead.
//
// +kubebuilder:validation:Pattern=`^[1-9][0-9]*(Ki|Mi|Gi|Ti)s$`
type SpeedLimit string

// BytesPerSecond returns the limit as a plain byte count per second. It returns
// an error when the value does not match SpeedLimitPattern, which can only
// happen for objects built in Go without going through API validation.
func (s SpeedLimit) BytesPerSecond() (int64, error) {
	// Match against the pattern rather than splitting the string by hand, so
	// this parser can never drift from the validation the API server applies.
	if !speedLimitRegexp.MatchString(string(s)) {
		return 0, fmt.Errorf("speed limit %q does not match %s", s, SpeedLimitPattern)
	}

	// The value is known to be well formed, so the unit is whatever prefix of
	// the trailing "s" is a key of speedLimitUnits. Looking the unit up in the
	// map rather than capturing it keeps this parser free of a second copy of
	// the pattern.
	amount, unit := string(s), ""
	for suffix := range speedLimitUnits {
		if strings.HasSuffix(amount, suffix+"s") {
			unit = suffix
			amount = strings.TrimSuffix(amount, suffix+"s")

			break
		}
	}

	if unit == "" {
		return 0, fmt.Errorf("speed limit %q has no known unit", s)
	}

	multiplier := speedLimitUnits[unit]

	value, err := strconv.ParseInt(amount, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("speed limit %q has an unparsable amount: %w", s, err)
	}

	// Reject overflow up front rather than letting the multiplication wrap
	// around into a small, silently wrong limit.
	if value > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("speed limit %q overflows bytes per second", s)
	}

	return value * multiplier, nil
}

// String returns the speed limit in its canonical "1Mis" form.
func (s SpeedLimit) String() string {
	return string(s)
}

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
	"regexp"
	"testing"
)

func TestSpeedLimitPattern(t *testing.T) {
	t.Parallel()

	pattern := regexp.MustCompile(SpeedLimitPattern)

	tests := []struct {
		name  string
		limit SpeedLimit
		valid bool
	}{
		{name: "kibibytes per second", limit: "100Kis", valid: true},
		{name: "mebibytes per second", limit: "1Mis", valid: true},
		{name: "gibibytes per second", limit: "3Gis", valid: true},
		{name: "tebibytes per second", limit: "1Tis", valid: true},
		{name: "zero means no throughput", limit: "0Mis", valid: false},
		{name: "leading zeros", limit: "007Mis", valid: false},

		{name: "missing unit", limit: "3", valid: false},
		{name: "missing trailing s", limit: "3Mi", valid: false},
		{name: "no numeric amount", limit: "Mis", valid: false},
		{name: "decimal multiplier", limit: "1MBs", valid: false},
		{name: "plain bytes", limit: "100s", valid: false},
		{name: "negative", limit: "-1Mis", valid: false},
		{name: "fractional", limit: "1.5Mis", valid: false},
		{name: "empty", limit: "", valid: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := pattern.MatchString(string(test.limit)); got != test.valid {
				t.Errorf("pattern.MatchString(%q) = %t, want %t", test.limit, got, test.valid)
			}
		})
	}
}

func TestSpeedLimitBytesPerSecond(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		limit   SpeedLimit
		want    int64
		wantErr bool
	}{
		{name: "kibibytes per second", limit: "1Kis", want: 1 << 10},
		{name: "mebibytes per second", limit: "1Mis", want: 1 << 20},
		{name: "gibibytes per second", limit: "3Gis", want: 3 << 30},
		{name: "tebibytes per second", limit: "1Tis", want: 1 << 40},
		{name: "leading zeros", limit: "007Mis", wantErr: true},
		{name: "zero amount would hang writers", limit: "0Mis", wantErr: true},

		{name: "unknown unit", limit: "3MBs", wantErr: true},
		{name: "bare amount without a unit", limit: "3s", wantErr: true},
		{name: "missing trailing s", limit: "3Mi", wantErr: true},
		{name: "no numeric amount", limit: "Mis", wantErr: true},
		{name: "empty", limit: "", wantErr: true},
		{name: "overflowing tebibytes", limit: "99999999999Tis", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := test.limit.BytesPerSecond()
			if test.wantErr {
				if err == nil {
					t.Fatalf("BytesPerSecond() error = nil, want an error (got %d)", got)
				}

				return
			}

			if err != nil {
				t.Fatalf("BytesPerSecond() error = %v, want nil", err)
			}

			if got != test.want {
				t.Errorf("BytesPerSecond() = %d, want %d", got, test.want)
			}
		})
	}
}

func TestSpeedLimitString(t *testing.T) {
	t.Parallel()

	if got := SpeedLimit("1Mis").String(); got != "1Mis" {
		t.Errorf("String() = %q, want %q", got, "1Mis")
	}
}

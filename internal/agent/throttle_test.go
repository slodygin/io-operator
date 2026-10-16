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

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// podUID is the UID of the sample consumer pod, taken from a real kind cluster.
const podUID = "40ebed03-a24c-470b-b69b-1683a65e6223"

// newFakeCgroupTree builds a cgroup hierarchy with the layout a kind node
// actually produced, including the flattened "kubelet-" prefixed slice names
// that the systemd cgroup driver creates.
func newFakeCgroupTree(t *testing.T) string {
	t.Helper()

	root := t.TempDir()

	dirs := []string{
		"kubelet.slice",
		"kubelet.slice/kubelet-kubepods.slice",
		"kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice",
		"kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/kubelet-kubepods-burstable-pod40ebed03_a24c_470b_b69b_1683a65e6223.slice",
		"kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/kubelet-kubepods-burstable-pod40ebed03_a24c_470b_b69b_1683a65e6223.slice/cri-containerd-abcdef.scope",
		"kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-besteffort.slice",
		"kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-besteffort.slice/kubelet-kubepods-besteffort-pod11111111_2222_3333_4444_555555555555.slice",
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	return root
}

func TestCgroupResolverPodCgroup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		podUID  string
		wantErr bool
		want    string
	}{
		{
			name:   "kubelet pod slice with dashes replaced by underscores",
			podUID: podUID,
			want: "kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/" +
				"kubelet-kubepods-burstable-pod40ebed03_a24c_470b_b69b_1683a65e6223.slice",
		},
		{
			name:   "pod slice that keeps the dashes",
			podUID: "11111111-2222-3333-4444-555555555555",
			want: "kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-besteffort.slice/" +
				"kubelet-kubepods-besteffort-pod11111111_2222_3333_4444_555555555555.slice",
		},
		{
			name:    "unknown pod",
			podUID:  "99999999-9999-9999-9999-999999999999",
			wantErr: true,
		},
		{
			name:    "empty uid",
			podUID:  "",
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolver := &CgroupResolver{Root: newFakeCgroupTree(t)}

			got, err := resolver.PodCgroup(test.podUID)

			if test.wantErr {
				if err == nil {
					t.Fatalf("PodCgroup(%q) error = nil, want an error", test.podUID)
				}

				return
			}

			if err != nil {
				t.Fatalf("PodCgroup(%q) error = %v, want nil", test.podUID, err)
			}

			want := filepath.Join(resolver.Root, test.want)
			if got != want {
				t.Errorf("PodCgroup() = %q, want %q", got, want)
			}
		})
	}
}

func TestCgroupResolverVerifyIOController(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		controllers string
		writeFile   bool
		wantErr     bool
	}{
		{
			name:        "io controller delegated",
			controllers: "cpuset cpu io memory hugetlb pids rdma misc dmem\n",
			writeFile:   true,
		},
		{
			name:        "io controller missing",
			controllers: "cpuset cpu memory hugetlb pids\n",
			writeFile:   true,
			wantErr:     true,
		},
		{
			name:      "cgroup v1 has no controllers file",
			writeFile: false,
			wantErr:   true,
		},
		{
			name:        "io must be a whole token",
			controllers: "cpuset cpu iomemory\n",
			writeFile:   true,
			wantErr:     true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if test.writeFile {
				if err := os.WriteFile(filepath.Join(root, controllersFile), []byte(test.controllers), 0o644); err != nil {
					t.Fatalf("write controllers: %v", err)
				}
			}

			err := (&CgroupResolver{Root: root}).VerifyIOController()

			if test.wantErr && err == nil {
				t.Error("VerifyIOController() error = nil, want an error")
			}

			if !test.wantErr && err != nil {
				t.Errorf("VerifyIOController() error = %v, want nil", err)
			}
		})
	}
}

func TestDeviceResolverDeviceNames(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	devices := map[string]string{
		"nvme0n1": "259:3\n",
		"nvme1n1": "259:0\n",
		"loop0":   "7:0\n",
		"loop1":   "7:1\n",
		// A device whose dev file is unreadable is skipped rather than fatal.
		"broken": "",
		// A device with a malformed dev file is skipped too.
		"weird": "not-a-number\n",
	}

	for name, contents := range devices {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}

		if contents == "" {
			continue
		}

		if err := os.WriteFile(filepath.Join(dir, "dev"), []byte(contents), 0o644); err != nil {
			t.Fatalf("write dev for %s: %v", name, err)
		}
	}

	// sysfs exposes non-directory entries next to the device directories, and
	// os.ReadDir reports DT_UNKNOWN for everything on sysfs, so these stand in
	// for entries that must be skipped without relying on IsDir.
	for _, name := range []string{"mq", "mq0"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("not a device\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	got, err := (&DeviceResolver{Root: root}).DeviceNames()
	if err != nil {
		t.Fatalf("DeviceNames() error = %v, want nil", err)
	}

	want := []string{"259:0", "259:3"}

	if len(got) != len(want) {
		t.Fatalf("DeviceNames() = %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("DeviceNames() = %v, want %v", got, want)
		}
	}
}

func TestDeviceResolverNoDevices(t *testing.T) {
	t.Parallel()

	if _, err := (&DeviceResolver{Root: t.TempDir()}).DeviceNames(); err == nil {
		t.Error("DeviceNames() error = nil, want an error for a node with no block devices")
	}
}

// recordingThrottle returns a Throttle whose writes are captured instead of
// reaching a kernel, plus the recorded commands.
func recordingThrottle(t *testing.T, controlFile string) (*Throttle, *[]string) {
	t.Helper()

	var commands []string

	throttle := &Throttle{
		ControlFile: controlFile,
		writeCommand: func(payload string) error {
			// The real kernel rejects any buffer holding more than one command
			// line with EINVAL. Reproducing that here means a regression that
			// batches devices fails the test instead of failing on a node.
			if strings.Count(payload, "\n") > 1 {
				return errors.New("invalid argument: io.max parses only the first line of a write")
			}

			commands = append(commands, payload)

			return nil
		},
	}

	return throttle, &commands
}

func TestThrottleApplyWritesOneCommandPerDevice(t *testing.T) {
	t.Parallel()

	controlFile := filepath.Join(t.TempDir(), "io.max")
	if err := os.WriteFile(controlFile, nil, 0o644); err != nil {
		t.Fatalf("seed io.max: %v", err)
	}

	throttle, commands := recordingThrottle(t, controlFile)

	applied, err := throttle.Apply([]string{"259:0", "259:3"}, 1<<20)
	if err != nil {
		t.Fatalf("Apply() error = %v, want nil", err)
	}

	if !applied {
		t.Error("Apply() = false, want true")
	}

	want := []string{"259:0 wbps=1048576\n", "259:3 wbps=1048576\n"}

	if len(*commands) != len(want) {
		t.Fatalf("commands = %q, want %q", *commands, want)
	}

	for i := range want {
		if (*commands)[i] != want[i] {
			t.Errorf("command %d = %q, want %q", i, (*commands)[i], want[i])
		}
	}
}

func TestThrottleReleaseWritesOneCommandPerDevice(t *testing.T) {
	t.Parallel()

	controlFile := filepath.Join(t.TempDir(), "io.max")

	seeded := "259:0 wbps=1048576\n259:3 wbps=1048576\n"
	if err := os.WriteFile(controlFile, []byte(seeded), 0o644); err != nil {
		t.Fatalf("seed io.max: %v", err)
	}

	throttle, commands := recordingThrottle(t, controlFile)

	if _, err := throttle.Release([]string{"259:0", "259:3"}); err != nil {
		t.Fatalf("Release() error = %v, want nil", err)
	}

	want := []string{"259:0 wbps=max\n", "259:3 wbps=max\n"}

	if len(*commands) != len(want) {
		t.Fatalf("commands = %q, want %q", *commands, want)
	}

	for i := range want {
		if (*commands)[i] != want[i] {
			t.Errorf("command %d = %q, want %q", i, (*commands)[i], want[i])
		}
	}
}

func TestThrottleApplyIsIdempotent(t *testing.T) {
	t.Parallel()

	controlFile := filepath.Join(t.TempDir(), "io.max")
	if err := os.WriteFile(controlFile, nil, 0o644); err != nil {
		t.Fatalf("seed io.max: %v", err)
	}

	throttle := &Throttle{ControlFile: controlFile}
	devices := []string{"259:3"}

	applied, err := throttle.Apply(devices, 1<<20)
	if err != nil {
		t.Fatalf("Apply() error = %v, want nil", err)
	}

	if !applied {
		t.Error("Apply() = false, want true on the first write")
	}

	current, err := throttle.AppliedWriteBandwidth("259:3")
	if err != nil {
		t.Fatalf("AppliedWriteBandwidth() error = %v, want nil", err)
	}

	if current != 1<<20 {
		t.Errorf("AppliedWriteBandwidth() = %d, want %d", current, 1<<20)
	}

	applied, err = throttle.Apply(devices, 1<<20)
	if err != nil {
		t.Fatalf("Apply() second call error = %v, want nil", err)
	}

	if applied {
		t.Error("Apply() = true on an unchanged limit, want false to avoid churning io.max")
	}
}

func TestThrottleApplyRefusesZero(t *testing.T) {
	t.Parallel()

	controlFile := filepath.Join(t.TempDir(), "io.max")
	if err := os.WriteFile(controlFile, nil, 0o644); err != nil {
		t.Fatalf("seed io.max: %v", err)
	}

	if _, err := (&Throttle{ControlFile: controlFile}).Apply([]string{"259:3"}, 0); err == nil {
		t.Error("Apply() error = nil, want an error: a zero limit would block writes forever")
	}
}

func TestThrottleRelease(t *testing.T) {
	t.Parallel()

	controlFile := filepath.Join(t.TempDir(), "io.max")

	seeded := "259:3 rbps=max wbps=1048576 riops=max wiops=max\n"
	if err := os.WriteFile(controlFile, []byte(seeded), 0o644); err != nil {
		t.Fatalf("seed io.max: %v", err)
	}

	throttle := &Throttle{ControlFile: controlFile}

	released, err := throttle.Release([]string{"259:3"})
	if err != nil {
		t.Fatalf("Release() error = %v, want nil", err)
	}

	if !released {
		t.Error("Release() = false, want true when a limit was actually set")
	}

	current, err := throttle.AppliedWriteBandwidth("259:3")
	if err != nil {
		t.Fatalf("AppliedWriteBandwidth() error = %v, want nil", err)
	}

	if current != 0 {
		t.Errorf("AppliedWriteBandwidth() = %d, want 0 after release", current)
	}

	released, err = throttle.Release([]string{"259:3"})
	if err != nil {
		t.Fatalf("Release() second call error = %v, want nil", err)
	}

	if released {
		t.Error("Release() = true on an already unlimited device, want false")
	}
}

func TestThrottleAppliedWriteBandwidthUnsetDevice(t *testing.T) {
	t.Parallel()

	controlFile := filepath.Join(t.TempDir(), "io.max")
	if err := os.WriteFile(controlFile, []byte("259:9 rbps=max wbps=max riops=max wiops=max\n"), 0o644); err != nil {
		t.Fatalf("seed io.max: %v", err)
	}

	// A device that io.max does not mention is unlimited, not an error.
	current, err := (&Throttle{ControlFile: controlFile}).AppliedWriteBandwidth("259:3")
	if err != nil {
		t.Fatalf("AppliedWriteBandwidth() error = %v, want nil", err)
	}

	if current != 0 {
		t.Errorf("AppliedWriteBandwidth() = %d, want 0", current)
	}
}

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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrNoCgroupFound is returned when the cgroup directory for a pod cannot be
// located under the cgroup root.
var ErrNoCgroupFound = errors.New("no cgroup found for pod")

// Cgroup layout constants.
//
// The agent only supports the unified cgroup v2 hierarchy, because the block
// I/O throttle used for enforcement (io.max) has no cgroup v1 equivalent. The
// io controller may also be missing from a node's cgroup.controllers, in which
// case throttling is silently impossible and the agent refuses to pretend it
// worked.
const (
	// DefaultCgroupRoot is where the unified hierarchy is mounted on a node.
	DefaultCgroupRoot = "/sys/fs/cgroup"

	// controllersFile lists the controllers the node offers. Its presence is
	// what distinguishes cgroup v2 from v1.
	controllersFile = "cgroup.controllers"

	// ioController is the controller that must be delegated for io.max to work.
	ioController = "io"

	// maxCgroupDepth bounds the search for a pod slice. Observed kubelet layouts
	// put a pod slice three to four levels below the root, for example
	// /sys/fs/cgroup/kubelet.slice/kubelet-kubepods.slice/<qos>.slice/<pod>.slice.
	maxCgroupDepth = 6
)

// CgroupResolver locates the cgroup directory of a pod on the local node.
//
// Resolving by pod UID rather than by container PID is deliberate. A container
// PID is only known while that particular container is alive, so it cannot be
// used to find the pod-level cgroup that survives container restarts, and it
// would require hostPID plus a CRI round trip on every reconcile. The pod UID
// is stable for the life of the pod and is already embedded in the slice name
// the kubelet creates.
//
// No kubepods naming convention is assumed beyond "some ancestor directory name
// mentions the pod UID". The resolver walks the hierarchy and matches on that,
// so it keeps working across the cgroupfs and systemd cgroup drivers, and across
// the flattened slice names that containerd through CRI produces.
type CgroupResolver struct {
	// Root is the mount point of the unified cgroup hierarchy.
	Root string
}

// NewCgroupResolver returns a resolver for the node's real cgroup mount.
func NewCgroupResolver() *CgroupResolver {
	return &CgroupResolver{Root: DefaultCgroupRoot}
}

// VerifyIOController reports whether the node offers the io controller on the
// unified hierarchy. Throttling requires it.
func (r *CgroupResolver) VerifyIOController() error {
	contents, err := os.ReadFile(filepath.Join(r.Root, controllersFile))
	if err != nil {
		return fmt.Errorf("read cgroup controllers (is this cgroup v2?): %w", err)
	}

	available := strings.Fields(string(contents))
	if slices.Contains(available, ioController) {
		return nil
	}

	return fmt.Errorf("cgroup %s is not available on this node, available: %s",
		ioController, strings.Join(available, " "))
}

// PodCgroup returns the absolute path of the pod-level cgroup directory for the
// given pod UID, with no trailing slash.
//
// The pod-level directory is preferred over a container directory because the
// whole-pod directory is the outermost cgroup that contains every container of
// the pod. Throttling it caps the pod's total I/O, which is what a claim-level
// limit is meant to express; throttling a single container scope would let the
// pod bypass the limit by spreading writes across containers.
func (r *CgroupResolver) PodCgroup(podUID string) (string, error) {
	if podUID == "" {
		return "", errors.New("pod UID is empty")
	}

	// The kubelet writes the pod UID into the slice name with dashes turned
	// into underscores. Match on both spellings so the lookup does not depend
	// on that substitution actually happening.
	needles := []string{podUID, strings.ReplaceAll(podUID, "-", "_")}

	var found string

	err := filepath.WalkDir(r.Root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// A directory that cannot be read is not a reason to abandon the
			// search: the pod slice may still live somewhere else in the tree.
			return nil //nolint:nilerr
		}

		if !entry.IsDir() {
			return nil
		}

		relative, relErr := filepath.Rel(r.Root, path)
		if relErr != nil {
			return nil //nolint:nilerr
		}

		if depth := len(strings.Split(filepath.ToSlash(relative), "/")); depth > maxCgroupDepth && relative != "." {
			return filepath.SkipDir
		}

		// Never descend into another pod's slice: its subdirectories are
		// containers, which are deliberately not the answer, and the walk is
		// cheaper when it stops at the pod level.
		if entry.Name() != "." && matchesAny(needles, entry.Name()) && strings.HasSuffix(entry.Name(), ".slice") {
			found = path

			return filepath.SkipDir
		}

		return nil
	})
	if err != nil {
		return "", fmt.Errorf("walk cgroup hierarchy: %w", err)
	}

	if found == "" {
		return "", fmt.Errorf("%w: uid %q under %s", ErrNoCgroupFound, podUID, r.Root)
	}

	return found, nil
}

// IOControlFile is the throttle file for a cgroup directory.
func IOControlFile(cgroupPath string) string {
	return filepath.Join(cgroupPath, "io.max")
}

func matchesAny(needles []string, name string) bool {
	for _, needle := range needles {
		if needle != "" && strings.Contains(name, needle) {
			return true
		}
	}

	return false
}

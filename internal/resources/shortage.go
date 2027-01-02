package resources

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// UnschedulableLimit is how long a pod may wait for a node before its start
// fails. It leaves a cluster autoscaler time to add one.
const UnschedulableLimit = 5 * time.Minute

// Insufficient explains which resources kept subject from starting and how much
// of each it requested.
func Insufficient(subject string, requests corev1.ResourceList, short ...corev1.ResourceName) string {
	names, amounts := make([]string, len(short)), make([]string, len(short))
	for i, name := range short {
		names[i] = string(name)
		if name == corev1.ResourceCPU {
			names[i] = "CPU"
		}
		amounts[i] = Amount(name, requests)
	}
	return "Insufficient " + strings.Join(names, " and ") + " to start " + subject +
		". Requested " + strings.Join(amounts, " and ") + "."
}

// Amount writes a quantity of a list as people read it, such as 4 GiB or 0.5 CPU.
func Amount(name corev1.ResourceName, list corev1.ResourceList) string {
	quantity := list[name]
	number := func(value float64) string {
		return strconv.FormatFloat(math.Round(value*100)/100, 'f', -1, 64)
	}
	switch value := quantity.AsApproximateFloat64(); {
	case name == corev1.ResourceCPU:
		return number(value) + " CPU"
	case name != corev1.ResourceMemory:
		return quantity.String() + " " + string(name)
	case value >= 1<<30:
		return number(value/(1<<30)) + " GiB"
	default:
		return number(value/(1<<20)) + " MiB"
	}
}

// Unschedulable explains why no node can take a pod with the given requests, or
// returns "" when the scheduler has not said so.
func Unschedulable(subject string, pod *corev1.Pod, requests corev1.ResourceList) string {
	i := slices.IndexFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable
	})
	if i < 0 {
		return ""
	}
	var short []corev1.ResourceName
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if strings.Contains(pod.Status.Conditions[i].Message, "Insufficient "+string(name)) {
			short = append(short, name)
		}
	}
	if len(short) == 0 {
		return "No machine in the cluster can run " + subject + ". Ask an administrator to check the placement settings and free capacity."
	}
	return Insufficient(subject, requests, short...) + " Ask an administrator to add capacity."
}

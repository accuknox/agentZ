package observer

import (
	"strings"
	"time"

	observerdb "github.com/accuknox/agentz/internal/observer/db"
	pb "github.com/kubearmor/KubeArmor/protobuf"
)

type kubeArmorRecord interface {
	GetNamespaceName() string
	GetPodName() string
	GetLabels() string
	GetOwner() *pb.Podowner
	GetUpdatedTime() string
	GetTimestamp() int64
	GetOperation() string
	GetProcessName() string
	GetParentProcessName() string
	GetResource() string
	GetSource() string
}

func kubeArmorLogEvent(item *pb.Log, agentName string) (event, bool) {
	if item.GetType() != "ContainerLog" {
		return event{}, false
	}
	return kubeArmorEvent(item, agentName, actionAllowed, sourceKubeArmorLog)
}

func kubeArmorAlertEvent(item *pb.Alert, agentName string) (event, bool) {
	action := actionAllowed
	if strings.Contains(item.GetAction(), "Block") {
		action = actionBlocked
	}
	return kubeArmorEvent(item, agentName, action, sourceKubeArmorAlert)
}

func kubeArmorEvent(item kubeArmorRecord, agentName, action, source string) (event, bool) {
	ns := item.GetNamespaceName()
	ts := eventTime(item.GetUpdatedTime(), item.GetTimestamp())
	switch item.GetOperation() {
	case "Process":
		process := processName(item.GetProcessName(), item.GetResource())
		if process == "" {
			return event{}, false
		}
		return event{
			process: &observerdb.InsertProcessEventsParams{
				TenantNamespace:   ns,
				AgentName:         agentName,
				EventTime:         ts,
				PodNamespace:      ns,
				PodName:           item.GetPodName(),
				Process:           process,
				ParentProcess:     item.GetParentProcessName(),
				CommandInvocation: commandLine(item.GetResource(), process),
				Action:            action,
				Source:            source,
			},
		}, true
	case "File":
		path := firstToken(item.GetResource())
		process := commandLine(item.GetProcessName(), firstToken(item.GetSource()))
		if path == "" || process == "" {
			return event{}, false
		}
		return event{
			file: &observerdb.InsertFileEventsParams{
				TenantNamespace:   ns,
				AgentName:         agentName,
				EventTime:         ts,
				PodNamespace:      ns,
				PodName:           item.GetPodName(),
				FilePathAccessed:  path,
				Process:           process,
				CommandInvocation: commandLine(item.GetSource(), process),
				Action:            action,
				Source:            source,
			},
		}, true
	default:
		return event{}, false
	}
}

func parseLabels(raw string) map[string]string {
	labels := map[string]string{}
	for item := range strings.SplitSeq(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		key, value, ok := strings.Cut(item, "=")
		if !ok || key == "" {
			continue
		}
		labels[key] = value
	}
	return labels
}

func eventTime(updated string, unix int64) time.Time {
	ts, err := time.Parse(time.RFC3339Nano, updated)
	if err == nil {
		return ts.UTC()
	}
	if unix > 0 {
		return time.Unix(unix, 0).UTC()
	}
	return time.Now().UTC()
}

func processName(processName, resource string) string {
	if processName != "" {
		return processName
	}
	return firstToken(resource)
}

func commandLine(primary, fallback string) string {
	primary = strings.TrimSpace(primary)
	if primary != "" {
		return primary
	}
	return fallback
}

func firstToken(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

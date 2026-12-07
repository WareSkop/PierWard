package telemetry

import (
	"fmt"
	"sort"
	"strings"

	"pierward/internal/protocol"
)

// PrometheusHostSnapshot represents the latest host telemetry state for a single agent.
type PrometheusHostSnapshot struct {
	AgentID  string
	Hostname string
	Status   string
	Metrics  protocol.HostMetricSample
}

// PrometheusContainerSnapshot represents the latest container telemetry state for an agent container.
type PrometheusContainerSnapshot struct {
	AgentID string
	Metrics protocol.ContainerMetricSample
}

func escapePromLabel(val string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(val)
}

// FormatPrometheusMetrics renders host and container snapshots in Prometheus exposition text format v0.0.4.
func FormatPrometheusMetrics(hosts []PrometheusHostSnapshot, containers []PrometheusContainerSnapshot) string {
	sortedHosts := append([]PrometheusHostSnapshot(nil), hosts...)
	sort.Slice(sortedHosts, func(i, j int) bool {
		return sortedHosts[i].AgentID < sortedHosts[j].AgentID
	})

	sortedContainers := append([]PrometheusContainerSnapshot(nil), containers...)
	sort.Slice(sortedContainers, func(i, j int) bool {
		if sortedContainers[i].AgentID != sortedContainers[j].AgentID {
			return sortedContainers[i].AgentID < sortedContainers[j].AgentID
		}
		return sortedContainers[i].Metrics.ContainerName < sortedContainers[j].Metrics.ContainerName
	})

	var b strings.Builder

	b.WriteString("# HELP pierward_agent_up Whether an enrolled PierWard agent is online (1) or offline (0).\n")
	b.WriteString("# TYPE pierward_agent_up gauge\n")
	for _, h := range sortedHosts {
		up := 0
		if h.Status == "online" {
			up = 1
		}
		fmt.Fprintf(&b, "pierward_agent_up{agent_id=\"%s\",hostname=\"%s\"} %d\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), up)
	}

	b.WriteString("# HELP pierward_host_cpu_percent Host CPU utilization percentage.\n")
	b.WriteString("# TYPE pierward_host_cpu_percent gauge\n")
	for _, h := range sortedHosts {
		fmt.Fprintf(&b, "pierward_host_cpu_percent{agent_id=\"%s\",hostname=\"%s\"} %.4f\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), h.Metrics.CPUPercent)
	}

	b.WriteString("# HELP pierward_host_load1 Host 1-minute load average.\n")
	b.WriteString("# TYPE pierward_host_load1 gauge\n")
	for _, h := range sortedHosts {
		fmt.Fprintf(&b, "pierward_host_load1{agent_id=\"%s\",hostname=\"%s\"} %.4f\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), h.Metrics.Load1)
	}

	b.WriteString("# HELP pierward_host_memory_total_bytes Total host memory in bytes.\n")
	b.WriteString("# TYPE pierward_host_memory_total_bytes gauge\n")
	for _, h := range sortedHosts {
		fmt.Fprintf(&b, "pierward_host_memory_total_bytes{agent_id=\"%s\",hostname=\"%s\"} %d\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), h.Metrics.MemTotalBytes)
	}

	b.WriteString("# HELP pierward_host_memory_used_bytes Used host memory in bytes.\n")
	b.WriteString("# TYPE pierward_host_memory_used_bytes gauge\n")
	for _, h := range sortedHosts {
		fmt.Fprintf(&b, "pierward_host_memory_used_bytes{agent_id=\"%s\",hostname=\"%s\"} %d\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), h.Metrics.MemUsedBytes)
	}

	b.WriteString("# HELP pierward_host_disk_total_bytes Total host root disk size in bytes.\n")
	b.WriteString("# TYPE pierward_host_disk_total_bytes gauge\n")
	for _, h := range sortedHosts {
		fmt.Fprintf(&b, "pierward_host_disk_total_bytes{agent_id=\"%s\",hostname=\"%s\"} %d\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), h.Metrics.DiskTotalBytes)
	}

	b.WriteString("# HELP pierward_host_disk_used_bytes Used host root disk space in bytes.\n")
	b.WriteString("# TYPE pierward_host_disk_used_bytes gauge\n")
	for _, h := range sortedHosts {
		fmt.Fprintf(&b, "pierward_host_disk_used_bytes{agent_id=\"%s\",hostname=\"%s\"} %d\n",
			escapePromLabel(h.AgentID), escapePromLabel(h.Hostname), h.Metrics.DiskUsedBytes)
	}

	b.WriteString("# HELP pierward_container_cpu_percent Container CPU utilization percentage.\n")
	b.WriteString("# TYPE pierward_container_cpu_percent gauge\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_cpu_percent{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %.4f\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.CPUPercent)
	}

	b.WriteString("# HELP pierward_container_memory_usage_bytes Container memory working set in bytes.\n")
	b.WriteString("# TYPE pierward_container_memory_usage_bytes gauge\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_memory_usage_bytes{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.MemUsageBytes)
	}

	b.WriteString("# HELP pierward_container_memory_limit_bytes Container memory limit in bytes.\n")
	b.WriteString("# TYPE pierward_container_memory_limit_bytes gauge\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_memory_limit_bytes{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.MemLimitBytes)
	}

	b.WriteString("# HELP pierward_container_network_rx_bytes Cumulative received network bytes.\n")
	b.WriteString("# TYPE pierward_container_network_rx_bytes counter\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_network_rx_bytes{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.NetRxBytes)
	}

	b.WriteString("# HELP pierward_container_network_tx_bytes Cumulative transmitted network bytes.\n")
	b.WriteString("# TYPE pierward_container_network_tx_bytes counter\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_network_tx_bytes{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.NetTxBytes)
	}

	b.WriteString("# HELP pierward_container_block_read_bytes Cumulative block read bytes.\n")
	b.WriteString("# TYPE pierward_container_block_read_bytes counter\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_block_read_bytes{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.BlkReadBytes)
	}

	b.WriteString("# HELP pierward_container_block_write_bytes Cumulative block write bytes.\n")
	b.WriteString("# TYPE pierward_container_block_write_bytes counter\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_block_write_bytes{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.BlkWriteBytes)
	}

	b.WriteString("# HELP pierward_container_pids Active process/thread count inside container.\n")
	b.WriteString("# TYPE pierward_container_pids gauge\n")
	for _, c := range sortedContainers {
		fmt.Fprintf(&b, "pierward_container_pids{agent_id=\"%s\",stack=\"%s\",container=\"%s\"} %d\n",
			escapePromLabel(c.AgentID), escapePromLabel(c.Metrics.StackName), escapePromLabel(c.Metrics.ContainerName), c.Metrics.PIDs)
	}

	return b.String()
}

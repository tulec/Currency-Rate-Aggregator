package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGrafanaDashboardConfiguration(t *testing.T) {
	var dashboard struct {
		Title         string `json:"title"`
		UID           string `json:"uid"`
		SchemaVersion int    `json:"schemaVersion"`
		Panels        []struct {
			Title   string `json:"title"`
			Type    string `json:"type"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}

	content := readProjectFile(t, "observability", "grafana", "dashboards", "currency-rate-aggregator.json")
	require.NoError(t, json.Unmarshal(content, &dashboard))
	require.Equal(t, "Currency Rate Aggregator", dashboard.Title)
	require.Equal(t, "currency-rate-aggregator", dashboard.UID)
	require.Positive(t, dashboard.SchemaVersion)
	require.Len(t, dashboard.Panels, 10)

	for _, panel := range dashboard.Panels {
		require.NotEmpty(t, panel.Title)
		require.NotEmpty(t, panel.Type)
		require.NotEmpty(t, panel.Targets)
		for _, target := range panel.Targets {
			require.NotEmpty(t, target.Expr, "panel %q has an empty PromQL expression", panel.Title)
		}
	}
}

func TestPrometheusAndGrafanaProvisioningConfiguration(t *testing.T) {
	prometheus := string(readProjectFile(t, "observability", "prometheus", "prometheus.yml"))
	require.Contains(t, prometheus, "job_name: currency-rate-aggregator")
	require.Contains(t, prometheus, "app:8080")
	require.Contains(t, prometheus, "/etc/prometheus/rules/*.yml")

	rules := string(readProjectFile(t, "observability", "prometheus", "rules", "currency-rate-aggregator.yml"))
	for _, alert := range []string{
		"CurrencyRateAggregatorDown",
		"CurrencyRateAggregatorHighHTTPErrorRate",
		"CurrencyRateAggregatorHighLatency",
		"CurrencyRateAggregatorBankSourceErrors",
	} {
		require.Contains(t, rules, "alert: "+alert)
	}

	datasource := string(readProjectFile(t, "observability", "grafana", "provisioning", "datasources", "prometheus.yml"))
	require.Contains(t, datasource, "uid: prometheus")
	require.Contains(t, datasource, "url: http://prometheus:9090")

	dashboardProvider := string(readProjectFile(t, "observability", "grafana", "provisioning", "dashboards", "dashboards.yml"))
	require.Contains(t, dashboardProvider, "path: /var/lib/grafana/dashboards")

	compose := string(readProjectFile(t, "docker-compose.yml"))
	require.Contains(t, compose, "prom/prometheus:v3.12.0")
	require.Contains(t, compose, "grafana/grafana:13.0.2")
}

func readProjectFile(t *testing.T, parts ...string) []byte {
	t.Helper()

	_, currentFile, _, ok := runtime.Caller(0)
	require.True(t, ok)

	root := filepath.Clean(filepath.Join(filepath.Dir(currentFile), "..", ".."))
	content, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
	require.NoError(t, err)
	return content
}

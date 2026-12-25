// Package rules has what Prometheus and Grafana need to watch any program on metap: rules with their tests, and a dashboard.
//
// The files are the thing itself: point Prometheus at alerts.yml, or keep a copy in the product and compare it with Files in
// a test. A product writes only the rules of its own business.
package rules

import "embed"

// Files are alerts.yml, alerts_test.yml and dashboard.json.
//
//go:embed alerts.yml alerts_test.yml dashboard.json
var Files embed.FS

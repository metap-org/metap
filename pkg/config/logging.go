package config

import (
	"github.com/metap-org/metap/pkg/kit/logs"

	"github.com/joho/godotenv"
)

// InitLogging sets up the default slog logger for every binary in this module — call this before
// anything else in main(), ahead of LoadConfig. LOG_LEVEL and LOG_FORMAT: package logs.
func InitLogging() {
	_ = godotenv.Load()

	logs.Init()
}

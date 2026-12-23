package main

// secretEnv are the environment variables that hold secrets of the host.
var secretEnv = []string{
	"SETU_PASSWORD",
	"SETU_TURN_PASSWORD",
	"OTEL_EXPORTER_OTLP_HEADERS",
	"OTEL_EXPORTER_OTLP_LOGS_HEADERS",
}

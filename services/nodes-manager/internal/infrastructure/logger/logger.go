package logger

import (
	"fmt"
	"log"
	"os"
	"strings"
)

// Logger defines the interface for logging
type Logger interface {
	Debug(msg string)
	Info(msg string)
	Warn(msg string)
	Error(msg string)
	Fatal(msg string)
}

// SimpleLogger is a simple implementation of Logger
type SimpleLogger struct {
	level  LogLevel
	format LogFormat
}

// LogLevel represents the logging level
type LogLevel int

const (
	DebugLevel LogLevel = iota
	InfoLevel
	WarnLevel
	ErrorLevel
	FatalLevel
)

// LogFormat represents the logging format
type LogFormat int

const (
	TextFormat LogFormat = iota
	JSONFormat
)

// NewLogger creates a new logger
func NewLogger(level string, format string) Logger {
	l := ParseLogLevel(level)
	f := ParseLogFormat(format)

	return &SimpleLogger{
		level:  l,
		format: f,
	}
}

// ParseLogLevel parses a log level string
func ParseLogLevel(level string) LogLevel {
	switch strings.ToLower(level) {
	case "debug":
		return DebugLevel
	case "info":
		return InfoLevel
	case "warn":
		return WarnLevel
	case "error":
		return ErrorLevel
	case "fatal":
		return FatalLevel
	default:
		return InfoLevel
	}
}

// ParseLogFormat parses a log format string
func ParseLogFormat(format string) LogFormat {
	switch strings.ToLower(format) {
	case "json":
		return JSONFormat
	case "text":
		return TextFormat
	default:
		return TextFormat
	}
}

// Debug logs a debug message
func (sl *SimpleLogger) Debug(msg string) {
	if sl.level <= DebugLevel {
		sl.log("DEBUG", msg)
	}
}

// Info logs an info message
func (sl *SimpleLogger) Info(msg string) {
	if sl.level <= InfoLevel {
		sl.log("INFO", msg)
	}
}

// Warn logs a warning message
func (sl *SimpleLogger) Warn(msg string) {
	if sl.level <= WarnLevel {
		sl.log("WARN", msg)
	}
}

// Error logs an error message
func (sl *SimpleLogger) Error(msg string) {
	if sl.level <= ErrorLevel {
		sl.log("ERROR", msg)
	}
}

// Fatal logs a fatal message and exits
func (sl *SimpleLogger) Fatal(msg string) {
	sl.log("FATAL", msg)
	os.Exit(1)
}

// log writes a log message
func (sl *SimpleLogger) log(level string, msg string) {
	if sl.format == JSONFormat {
		// JSON format: {"timestamp":"...","level":"...","message":"..."}
		// TODO: Implement JSON logging
		fmt.Printf("{\"level\":\"%s\",\"message\":\"%s\"}\n", level, msg)
	} else {
		// Text format
		log.Printf("[%s] %s\n", level, msg)
	}
}

// Package logsetup turns the log settings of nps and npc into slogx
// configuration, the same way for both.
package logsetup

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/djylb/slogx"
)

// Options are the log settings as nps.conf and the npc flags give them.
type Options struct {
	Output   string // stdout, file, both, off
	Format   string // text, json
	Level    string
	Path     string // file; relative to Dir
	Security string // security log file; relative to Dir
	Dir      string
	MaxSize  int // MB
	MaxFiles int
	MaxDays  int
	// Memory keeps the last entries in memory (npc SDK, a log viewer).
	Memory   int
	Compress bool
	// Service: a service has no console, so stdout means the file.
	Service bool
	// Secrets writes keys and passwords in lines, for development
	// (slogx.Config.LogSecrets).
	Secrets bool
	// Instance, when set, is written as instance= on every line.
	Instance string
}

// Config returns the slogx configuration of o.
func (o Options) Config() (slogx.Config, error) {
	out := strings.ToLower(strings.TrimSpace(o.Output))
	switch out {
	case "", "stdout":
		out = "stdout"
	case "false":
		out = "off"
	case "file", "both", "off":
	default:
		return slogx.Config{}, fmt.Errorf("unknown log output %q (stdout, file, both, off)", o.Output)
	}
	path := o.Path
	switch strings.ToLower(path) {
	case "off", "false", "docker", "/dev/null":
		path = ""
	}
	if path == "" && (out == "file" || out == "both") {
		out = "stdout"
	}
	if o.Service && out == "stdout" && path != "" {
		out = "file"
	}
	c := slogx.Config{Console: slogx.ConsoleStdout, Level: o.Level, Memory: o.Memory, LogSecrets: o.Secrets}
	if o.Instance != "" {
		c.Attrs = []slog.Attr{slog.String("instance", o.Instance)}
	}
	if out == "file" || out == "off" {
		c.Console = slogx.ConsoleOff
	}
	switch strings.ToLower(o.Format) {
	case "", "auto":
		// pretty on a terminal, logfmt elsewhere
	case "text", "logfmt":
		c.Format = slogx.Text
	case "json":
		c.Format = slogx.JSON
	default:
		return slogx.Config{}, fmt.Errorf("unknown log format %q (auto, text, json)", o.Format)
	}
	rot := func(p string) slogx.Rotation {
		if p != "" && !filepath.IsAbs(p) {
			p = filepath.Join(o.Dir, p)
		}
		size := int64(o.MaxSize) << 20
		if o.MaxSize <= 0 {
			size = -1
		}
		return slogx.Rotation{Path: p, MaxSize: size, MaxFiles: o.MaxFiles,
			MaxAge: time.Duration(o.MaxDays) * 24 * time.Hour, Compress: o.Compress}
	}
	if out == "file" || out == "both" {
		c.File = rot(path)
	}
	if o.Security != "" {
		c.SecurityFile = rot(o.Security)
	}
	return c, nil
}

// Apply configures slogx.Default as o says and sends the standard library's
// logger to it.
func Apply(o Options) error {
	c, err := o.Config()
	if err != nil {
		return err
	}
	if err := slogx.Default.Configure(c); err != nil {
		return err
	}
	_ = slogx.CaptureStdLog(slogx.Module("lib"), slog.LevelWarn) // the error names a refused recursive target, the settings stay
	return nil
}

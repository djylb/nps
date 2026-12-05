//go:build !sdk

package main

import (
	"context"
	"errors"
	goflag "flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/djylb/nps/bridge/legacy"
	"github.com/djylb/nps/client"
	"github.com/djylb/nps/client/launch"
	"github.com/djylb/nps/internal/cliargs"
	"github.com/djylb/nps/internal/logsetup"
	"github.com/djylb/nps/lib/clock"
	"github.com/djylb/nps/lib/config"
	"github.com/djylb/nps/lib/connprofile"
	"github.com/djylb/nps/lib/crypt"
	"github.com/djylb/nps/lib/install"
	"github.com/djylb/nps/lib/installid"
	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/nps/lib/netaddr"
	"github.com/djylb/nps/lib/runenv"
	"github.com/djylb/nps/lib/version"
	"github.com/djylb/slogx"
	"github.com/kardianos/service"
	flag "github.com/spf13/pflag"
	_ "golang.org/x/crypto/x509roots/fallback"
)

var (
	log    = slogx.Module("client")
	cfgLog = slogx.Module("config")
)

// Config
// The log defaults: a file, except on OpenWrt, where npc run as a service
// logs nothing unless told to (runenv.LogDefaults); run by hand it logs to
// the console (configureLogging).
var defaultLogType, defaultLogMaxSize, defaultLogMaxFiles = runenv.LogDefaults("file", 5, 10)

var (
	ver            = flag.BoolP("version", "v", false, "Show current version")
	serverAddr     = flag.StringP("server", "s", "", "Server profiles, separated by ',', each one or more carrier candidates separated by '|' (eg: \"tls://a.com:8025|wss://a.com:443/ws?tier=1\" or \"ip1:port1,ip2:port2\")")
	verifyKey      = flag.StringP("vkey", "k", "", "Authentication key (eg: vkey1,vkey2)")
	connType       = flag.StringP("type", "t", "tcp", "Connection type with the server (tcp|tls|kcp|quic|ws|wss) (eg: tcp,tls)")
	pipes          = flag.String("pipes", connprofile.PipesSingle, "Pipes of a connection (single|multi); multi works on the new protocol, the old one runs single")
	schedulerUp    = flag.String("scheduler_up", "", "New protocol: how npc schedules sending over its pipes (affinity|session_affinity|spread_eta|spread_round_robin|spread_rate_weighted)")
	_              = flag.StringP("config", "c", "", "Configuration file path (path1,path2)")
	proxyUrl       = flag.String("proxy", "", "Proxy URL: http, https, socks5, socks5h, socks4 or socks4a (eg: socks5://user:pass@127.0.0.1:9007)")
	localIP        = flag.String("local_ip", "", "Local source IP for outbound connections")
	localIPForward = flag.Bool("local_ip_forward", false, "Apply local_ip to tunnel forwarding egress for public IP/domain targets")
	_              = flag.String("local_type", config.LocalTCPUDP, "Point-to-point access listener (tcp|udp|tcp_udp|mixed|socks5|http|transparent)")
	_              = flag.String("conn_mode", config.ConnAuto, "Point-to-point access connection (auto|relay|direct)")
	_              = flag.Int("local_port", 2000, "Point-to-point access local port")
	_              = flag.String("password", "", "Earlier form of one point-to-point access: its key (write -L instead)")
	_              = flag.String("target", "", "Earlier form of one point-to-point access: its destination (write -L instead)")
	_              = flag.Bool("local_proxy", false, "Secret enable proxy local (true or false)")
	disableRemote  = flag.Bool("disable_remote_update", false, "Ignore update requests from the server (true or false)")
	registerTime   = flag.Int("time", 2, "Register time in hours")
	logType        = flag.String("log", defaultLogType, "Log output mode (stdout|file|both|off)")
	logLevel       = flag.String("log_level", "info", "Log level (trace|debug|info|warn|error|off), with per-module levels: info,p2p=debug")
	logPath        = flag.String("log_path", "", "NPC log path (empty to use default, 'off' to disable)")
	logMaxSize     = flag.Int("log_max_size", defaultLogMaxSize, "Maximum log file size in MB before rotation (0 to disable)")
	logMaxDays     = flag.Int("log_max_days", 7, "Number of days to retain old log files (0 to disable)")
	logMaxFiles    = flag.Int("log_max_files", defaultLogMaxFiles, "Maximum number of log files to retain (0 to disable)")
	logCompress    = flag.Bool("log_compress", false, "Compress rotated log files (true or false)")
	logInstance    = flag.String("log_instance", "", "Name written as instance= on every log line, to tell npc instances apart")
	logSecrets     = flag.Bool("log_secrets", false, "Write keys and passwords in log lines, for development (never in production)")
	logFormat      = flag.String("log_format", "auto", "Log line format (auto|text|json); auto is coloured on a terminal, logfmt elsewhere")
	debug          = flag.Bool("debug", true, "Log to the console when -log is not given (false for services)")
	pprofAddr      = flag.String("pprof", "", "PProf debug address (ip:port)")
	skipVerify     = flag.Bool("skip_verify", false, "Skip verification of server certificate")
	urlAccess      = flag.Bool("launch_url_access", false, "Let a -launch URL define access (local listeners) too")
	keepAlive      = flag.Int("keepalive", 0, "KeepAlive Period in seconds")
	dnsServer      = flag.String("dns_server", "8.8.8.8", "DNS server for domain lookup")
	ntpServer      = flag.String("ntp_server", "", "NTP server for time synchronization")
	updateMirrors  = flag.String("update_mirrors", "", "Extra download mirrors for updates, comma-separated base URLs, tried after the default sources")
	installID      = flag.String("install_id", "", "Install ID source: empty derives it from the machine or a state file, \"off\" sends none, anything else is used as the secret")
	ntpInterval    = flag.Int("ntp_interval", 5, "interval between NTP synchronizations (minutes)")
	timezone       = flag.String("timezone", "", "Time zone to use for time(eg: Asia/Shanghai)")
	genTOTP        = flag.Bool("gen2fa", false, "Generate TOTP Secret")
	getTOTP        = flag.String("get2fa", "", "Get TOTP Code")
	autoReconnect  = flag.Bool("auto_reconnect", true, "Auto Reconnect")
	// Temporary, until npc has moved to the core protocol: off by default.
	compressMaxWindow    = flag.Uint64("compress_max_window", 0, "New protocol: largest zstd window of a compressed link, bytes (default 8 MiB)")
	compressMaxRatio     = flag.Int64("compress_max_ratio", 0, "New protocol: largest expansion of a compressed link (default 4096, negative: no check)")
	sessionResumeTimeout = flag.Int("session_resume_timeout", 0, "New protocol: seconds a session that lost all its connections waits for one (0: 30, negative: no resume); a server's setting replaces it")
	sessionUsageInterval = flag.Int("session_usage_interval", 0, "New protocol: seconds between the reports of the direct traffic of the links this client provides (0: 60, negative: never)")
	udp5IdleTimeout      = flag.Int("socks5_udp_idle_timeout", 300, "New protocol: seconds a SOCKS5 UDP association of the exit stays without traffic, as a backstop to the entry's timeout")
	sessionMaxLanes      = flag.Int("session_max_lanes", 0, "Lanes accepted per QUIC pipe on the new protocol: 0 is 16, 1 turns lanes off")
	p2pVisitorKeepServer = flag.Bool("p2p_visitor_keep_server", false, "Keep the server connection of a point-to-point visitor while it is idle (new protocol)")
	relayIdle            = flag.Int("relay_idle", 0, "Seconds a relay stands by once the direct path is up, then it closes (new protocol; 0: 60)")
	newProtocolPin       = flag.String("new_protocol_pin", "", "Hex key id the server must have on the new protocol (default: none)")
	launchInputs         = flag.StringArray("launch", nil, "A connection, repeatable: npc:// launch link, @file, http(s) URL of a configuration, or base64 (npc launch pack); also NPC_LAUNCH, one per line")
	_                    = flag.StringArrayP("local", "L", nil, "A local point-to-point access, repeatable: \"tcp://:2000?access=KEY&target=10.0.0.5:53&conn_mode=auto&via=NAME\" (tcp, udp, tcp_udp, mixed, socks5, http, transparent; mixed, socks5 and http take auth=user:pass), or @file with one per line")
	reveal               = flag.Bool("reveal", false, "npc launch show: print vkeys, access keys and proxy passwords")
)

func main() {
	flag.CommandLine.SetNormalizeFunc(func(f *flag.FlagSet, name string) flag.NormalizedName {
		name = strings.ReplaceAll(name, "-", "_")
		name = strings.ReplaceAll(name, ".", "_")
		return flag.NormalizedName(name)
	})
	flag.CommandLine.SortFlags = false
	flag.CommandLine.SetInterspersed(true)
	flag.CommandLine.AddGoFlagSet(goflag.CommandLine)
	localArgs, warnings := cliargs.NPCLocal(os.Args[1:])
	prepared, prepWarnings := cliargs.Prepare(flag.CommandLine, localArgs, cliargs.NPC, "install", "start", "stop", "uninstall", "restart", "status", "register", "update", "update-force", "version", "launch")
	os.Args = append(os.Args[:1], prepared...)
	argWarnings = append(warnings, prepWarnings...)
	flag.Parse()

	args := flag.Args()
	var cmd string
	if len(args) > 0 {
		cmd = args[0]
	}

	// TOTP
	if *genTOTP {
		crypt.PrintTOTPSecret()
		return
	}
	if *getTOTP != "" {
		crypt.PrintTOTPCode(*getTOTP)
		return
	}
	// Version
	if *ver || cmd == "version" {
		version.PrintVersion(legacy.CoreVersion(legacy.LatestIndex))
		return
	}
	launch.URLAccess = *urlAccess
	if cmd == "launch" {
		setCoreDefaults()
		os.Exit(launchCommand(flag.CommandLine, args[1:]))
	}
	install.RecoverUpdate()
	client.AutoReconnect = *autoReconnect
	client.LocalIPForward = *localIPForward
	crypt.SkipVerify = *skipVerify
	if *urlAccess {
		cfgLog.Warn("launch URLs may define access: the content of those URLs decides which local ports npc opens")
	}

	// Timezone
	if err := clock.SetTimezone(*timezone); err != nil {
		cfgLog.Warn("set timezone failed", "err", err)
	}

	// Log
	configureLogging()
	watchReopen()

	// DNS
	netaddr.SetCustomDNS(*dnsServer)

	// NTP
	clock.SetNtpServer(*ntpServer)
	clock.SetNtpInterval(time.Duration(*ntpInterval) * time.Minute)

	client.SetUpdateMirrors(*updateMirrors)
	installid.Configure(*installID)

	// KeepAlive
	if *keepAlive > 0 {
		interval := time.Duration(*keepAlive) * time.Second
		client.QuicConfig.KeepAlivePeriod = interval
		legacy.SetPingInterval(interval)
	}

	// Init
	options := make(service.KeyValue)
	svcConfig := &service.Config{
		Name:        "Npc",
		DisplayName: "nps内网穿透客户端",
		Description: "一款轻量级、功能强大的内网穿透代理服务器。支持tcp、udp流量转发，支持内网http代理、内网socks5代理，同时支持snappy压缩、站点保护、加密传输、多路复用、header修改等。支持web图形化管理，集成多用户模式。",
		Option:      options,
	}

	// 平台相关的服务设置
	install.ConfigureService(svcConfig)
	if !*disableRemote {
		client.RemoteUpdate = func() error {
			u, err := install.UpdateSelf("npc", svcConfig.Name)
			if u == nil {
				if err == nil {
					log.Info("remote update not needed", "reason", "latest", "version", version.VERSION)
				}
				return err
			}
			slogx.Emit(context.Background(), log, &logevent.UpdateApplied, "from", version.VERSION, "to", u.Version)
			return u.Restart()
		}
	}

	// 创建服务
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prg := NewNpc(ctx)
	s, err := service.New(prg, svcConfig)
	if cmd == "update" || cmd == "update-force" {
		if err != nil {
			log.Warn("service manager unavailable", "err", err)
			s = nil
		}
		res, err := install.Update(context.Background(), "npc", svcConfig.Name, install.UpdateOptions{Force: cmd == "update-force"})
		// Update reports its own failure as update_failed.
		if err == nil && res != nil {
			if err = install.RestartAfterUpdate(s, svcConfig.Name, res); err != nil {
				log.Error("restart after update failed", "err", err)
			}
		}
		if res != nil {
			install.WarnOldProcesses(res.Running)
		}
		if err != nil {
			os.Exit(1)
		}
		return
	}
	if err != nil {
		log.Warn("service manager unavailable", "err", err)
		run(ctx, cancel)
		// run without service
		wg := sync.WaitGroup{}
		wg.Add(1)
		wg.Wait()
		return
	}

	// 处理服务命令
	switch cmd {
	case "status":
		setCoreDefaults()
		conns, err := commandConns(flag.CommandLine, launchPayloads())
		if err == nil {
			err = runCommand(conns, client.GetTaskStatus)
		}
		if err != nil {
			log.Error("status failed", "err", err)
			os.Exit(1)
		}
		return
	case "register":
		setCoreDefaults()
		conns, err := commandConns(flag.CommandLine, launchPayloads())
		if err == nil {
			err = runCommand(conns, func(cfg *config.CommonConfig) error { return client.RegisterLocalIP(cfg, *registerTime) })
		}
		if err != nil {
			log.Error("register failed", "err", err)
			os.Exit(1)
		}
		return
	case "start", "stop", "restart":
		if err := install.ControlService(s, svcConfig.Name, cmd); err != nil {
			log.Error("service control failed", "action", cmd, "detail", strings.Join(service.ControlAction[:], ","), "err", err)
		}
		return
	case "install":
		_ = install.UninstallService(s, svcConfig.Name)
		binPath, err := install.NPC()
		if err != nil {
			log.Error("install failed", "err", err)
			os.Exit(1)
		}
		svcConfig.Executable = binPath
		confDir := filepath.Join(runenv.GetInstallPath(), "conf")
		svcArgs, files, err := serviceArguments(flag.CommandLine, confDir, os.Getenv("NPC_LAUNCH"))
		if err == nil {
			err = writeServiceFiles(confDir, files)
		}
		if err != nil {
			log.Error("install failed", "err", err)
			os.Exit(1)
		}
		svcConfig.Arguments = svcArgs
		install.SetServiceScripts(svcConfig)
		if s, err = service.New(prg, svcConfig); err != nil {
			log.Error("create service failed", "err", err)
			return
		}
		if err := service.Control(s, "install"); err != nil {
			log.Error("install service failed", "err", err)
			os.Exit(1)
		}
		install.LinkServiceStart(svcConfig.Name)
		return
	case "uninstall":
		if err := install.UninstallService(s, svcConfig.Name); err != nil {
			log.Error("service control failed", "action", cmd, "err", err)
		}
		return
	}
	_ = s.Run()
}

// argWarnings are the warnings about command-line arguments of earlier
// versions or unknown ones (cliargs.Prepare); they are logged once logging
// is set up.
var argWarnings []string

// warnArgs logs argWarnings, or writes them to standard error when the log
// is off, as an OpenWrt init script sets, so that they still reach the
// system log.
func warnArgs(logOff bool) {
	for _, w := range argWarnings {
		if logOff {
			_, _ = fmt.Fprintln(os.Stderr, "WARN", w)
			continue
		}
		cfgLog.Warn("command line argument", "detail", w)
	}
}

// Log configure
func configureLogging() {
	if strings.EqualFold(*logType, "false") {
		*logType = "off"
	}
	// An interactive run logs to the console unless -log says otherwise,
	// also where the default is off (OpenWrt), so that a failed start shows;
	// an installed service passes -debug=false and logs as -log says, and a
	// run of the init system keeps the default.
	if *debug && !flag.CommandLine.Changed("log") && (*logType != "off" || service.Interactive()) {
		if *logType != "both" {
			*logType = "stdout"
		}
	}
	if *logPath == "" || strings.EqualFold(*logPath, "on") || strings.EqualFold(*logPath, "true") {
		*logPath = runenv.GetNpcLogPath()
	}
	err := logsetup.Apply(logsetup.Options{
		Output: *logType, Format: *logFormat, Level: *logLevel, Path: *logPath, Dir: runenv.GetRunPath(),
		MaxSize: *logMaxSize, MaxFiles: *logMaxFiles, MaxDays: *logMaxDays, Compress: *logCompress,
		Secrets: *logSecrets, Instance: *logInstance,
	})
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "log:", err)
		os.Exit(1)
	}
	warnArgs(strings.EqualFold(*logType, "off"))
}

type Npc struct {
	ctx    context.Context
	cancel context.CancelFunc
	exit   chan struct{}
}

func NewNpc(pCtx context.Context) *Npc {
	ctx, cancel := context.WithCancel(pCtx)
	return &Npc{
		ctx:    ctx,
		exit:   make(chan struct{}),
		cancel: cancel,
	}
}

func (p *Npc) Start(_ service.Service) error {
	go func() { _ = p.run() }()
	return nil
}

func (p *Npc) Stop(_ service.Service) error {
	close(p.exit)
	p.cancel()
	if service.Interactive() {
		os.Exit(0)
	}
	return nil
}

func (p *Npc) run() error {
	defer func() {
		if err := recover(); err != nil {
			const size = 64 << 10
			buf := make([]byte, size)
			buf = buf[:runtime.Stack(buf, false)]
			log.Error("panic", "err", err, "stack", string(buf))
		}
	}()
	run(p.ctx, p.cancel)
	<-p.exit
	slogx.Emit(context.Background(), log, &logevent.Stopping, "version", version.VERSION, "role", "npc")
	_ = slogx.Default.Flush()
	return nil
}

// 主运行逻辑
func run(ctx context.Context, cancel context.CancelFunc) {
	install.StartUpdate()
	runenv.InitPProfByAddr(*pprofAddr)
	if n := runenv.SetSoftMemoryLimit(); n > 0 {
		log.Info("soft memory limit set", "bytes", n)
	}
	setCoreDefaults()
	mode, err := connprofile.ParsePipes(*pipes)
	if err != nil {
		cfgLog.Error("invalid command line", "err", err)
		os.Exit(1)
	}
	_ = mode
	if _, err := connprofile.ParseScheduler(*schedulerUp); err != nil {
		cfgLog.Error("invalid command line", "err", err)
		os.Exit(1)
	}
	sources, locals, err := launchSpec(flag.CommandLine, launchPayloads())
	if err != nil {
		cfgLog.Error("invalid command line", "err", err)
		os.Exit(1)
	}
	startLaunch(ctx, cancel, sources, locals)
}

// fail stops every client of this process and exits with a non-zero code.
func fail(cancel context.CancelFunc, err error) {
	log.Error("npc stopped", "err", err)
	cancel()
	os.Exit(1)
}

// commandLineMode reports whether npc runs from -server and -vkey rather
// than a config file. Both or neither must be given: with only one, such as
// after a misspelt flag was ignored, npc stops instead of quietly reading a
// config file.
func commandLineMode(server, vkey string) (bool, error) {
	switch {
	case server != "" && vkey != "":
		return true, nil
	case server == "" && vkey == "":
		return false, nil
	case server == "":
		return false, errors.New("-vkey is set but -server is not; give both, or neither to use a config file")
	default:
		return false, errors.New("-server is set but -vkey is not; give both, or neither to use a config file")
	}
}

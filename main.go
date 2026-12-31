package main

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tangshunrong/airu-gateway/internal/app"
	"github.com/tangshunrong/airu-gateway/internal/config"
	"github.com/tangshunrong/airu-gateway/internal/secretbox"
	"github.com/tangshunrong/airu-gateway/internal/util"
)

const helpText = `Airu v0.1.0 — 通用 LLM 推理调度网关（vLLM / OpenAI 兼容 / 加速卡指标感知，Go 单二进制）

用法：
  airu [选项]

选项：
  --port <端口>           监听端口（默认 8080，环境变量 AIRU_PORT）
  --host <地址>           监听地址（默认 0.0.0.0，环境变量 AIRU_HOST）
  --data-dir <目录>       数据目录，存放 config.json 与守护状态（默认 ~/.airu，
                          环境变量 AIRU_DATA_DIR）
  --config <文件>         指定配置文件路径（默认 <data-dir>/config.json，环境变量 AIRU_CONFIG）
  --admin-token <令牌>    管理 API 令牌（作为超级用户 Bearer Token 使用；环境变量 AIRU_ADMIN_TOKEN）
  --admin-user <用户名>    管理员登录用户名（默认 admin；环境变量 AIRU_ADMIN_USER）
  --admin-password <密码>  管理员登录密码（未设置时首次启动自动生成随机密码；环境变量 AIRU_ADMIN_PASSWORD）
  --super-user <用户名>    超级用户登录用户名（默认 superadmin；环境变量 AIRU_SUPER_USER）
  --super-password <密码>  超级用户登录密码（未设置时首次启动自动生成随机密码；环境变量 AIRU_SUPER_PASSWORD）
  --daemon                以内置守护进程方式运行：父进程看门狗监控工作进程 /healthz，
                          崩溃、卡死、内存超限时自动重启（生产推荐）
  --worker                内部参数：作为 --daemon 的工作进程运行（一般无需手工指定）
  --healthcheck           探测本机 /healthz，健康返回退出码 0，否则返回 1（用于容器/脚本健康检查）
  --check-config          只校验配置文件（语法/字段/引用），不启动服务；有效返回退出码 0
  --reset-password <角色>  离线重置登录密码（角色：admin 或 superuser）：生成强随机密码，
                          将 PBKDF2 哈希写入 <data-dir>/auth-state.json 并仅打印一次新密码
  --rekey                 用当前主密钥重新加密 config.json、api-keys.json（及认证状态中的 MFA 密钥）；
                          轮换主密钥时先配置新密钥并通过 AIRU_MASTER_KEY_PREVIOUS 或
                          encryption.previousKeyFiles 提供旧密钥用于解密
  --backup <文件.gz>       备份数据目录（配置、登录状态、API Key、配额、报表、审计等）到 gzip 压缩归档
  --restore <文件.gz>      从备份恢复数据目录（目标非空时需同时加 --force 才会覆盖）
  --force                  --restore 时允许覆盖非空数据目录
  -v, --version           显示版本
  -h, --help              显示帮助

示例：
  ./airu --port 8080 --daemon
  ./airu --data-dir /var/lib/airu --admin-token 's3cret'

部署后访问 http://<服务器IP>:<端口>/ 打开运行看板与配置中心；
OpenAI 兼容接口位于 http://<服务器IP>:<端口>/v1/chat/completions。
`

type cliOptions struct {
	port          *string
	host          *string
	dataDir       *string
	configPath    *string
	adminToken    *string
	adminUser     *string
	adminPassword *string
	superUser     *string
	superPassword *string
	daemon        bool
	worker        bool
	healthcheck   bool
	checkConfig   bool
	resetPassword string
	rekey         bool
	backupPath    string
	restorePath   string
	force         bool
	version       bool
	help          bool
}

func parseArgs(argv []string) (*cliOptions, error) {
	opts := &cliOptions{}
	takeValue := func(name, inline string, hasInline bool, i int) (string, int, error) {
		if hasInline {
			return inline, i, nil
		}
		if i+1 >= len(argv) {
			return "", i, fmt.Errorf("%s 需要一个参数值", name)
		}
		return argv[i+1], i + 1, nil
	}
	for i := 0; i < len(argv); i++ {
		raw := argv[i]
		name := raw
		inline := ""
		hasInline := false
		if idx := strings.Index(raw, "="); idx != -1 {
			name = raw[:idx]
			inline = raw[idx+1:]
			hasInline = true
		}
		switch name {
		case "--port":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.port = &v
			i = next
		case "--host":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.host = &v
			i = next
		case "--data-dir":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.dataDir = &v
			i = next
		case "--config":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.configPath = &v
			i = next
		case "--admin-token":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.adminToken = &v
			i = next
		case "--admin-user":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.adminUser = &v
			i = next
		case "--admin-password":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.adminPassword = &v
			i = next
		case "--super-user":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.superUser = &v
			i = next
		case "--super-password":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.superPassword = &v
			i = next
		case "--daemon":
			opts.daemon = true
		case "--worker":
			opts.worker = true
		case "--healthcheck":
			opts.healthcheck = true
		case "--check-config":
			opts.checkConfig = true
		case "--reset-password":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.resetPassword = v
			i = next
		case "--rekey":
			opts.rekey = true
		case "--backup":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.backupPath = v
			i = next
		case "--restore":
			v, next, err := takeValue(name, inline, hasInline, i)
			if err != nil {
				return nil, err
			}
			opts.restorePath = v
			i = next
		case "--force":
			opts.force = true
		case "-v", "--version":
			opts.version = true
		case "-h", "--help":
			opts.help = true
		default:
			return nil, fmt.Errorf("未知参数：%s（使用 --help 查看用法）", raw)
		}
	}
	return opts, nil
}

type resolvedOptions struct {
	Port          int
	Host          string
	DataDir       string
	ConfigPath    string
	AdminToken    string
	AdminUser     string
	AdminPassword string
	SuperUser     string
	SuperPassword string
	ClusterSecret string
}

func resolveOptions(opts *cliOptions) (*resolvedOptions, error) {
	portRaw := strconv.Itoa(util.DefaultPort)
	if opts.port != nil {
		portRaw = *opts.port
	} else if env := os.Getenv("AIRU_PORT"); env != "" {
		portRaw = env
	}
	port, err := strconv.Atoi(strings.TrimSpace(portRaw))
	if err != nil || port < 0 || port > 65535 {
		return nil, fmt.Errorf("端口无效：%s（应为 0-65535 的整数）", portRaw)
	}
	host := util.DefaultHost
	if opts.host != nil {
		host = strings.TrimSpace(*opts.host)
	} else if env := strings.TrimSpace(os.Getenv("AIRU_HOST")); env != "" {
		host = env
	}
	if host == "" {
		host = util.DefaultHost
	}
	dataDirRaw := ""
	if opts.dataDir != nil {
		dataDirRaw = *opts.dataDir
	}
	dataDir := config.ResolveDataDir(dataDirRaw)
	configCli := ""
	if opts.configPath != nil {
		configCli = *opts.configPath
	}
	configPath := config.ResolveConfigPath(dataDir, configCli)
	adminToken := ""
	if opts.adminToken != nil {
		adminToken = strings.TrimSpace(*opts.adminToken)
	} else {
		adminToken = strings.TrimSpace(os.Getenv("AIRU_ADMIN_TOKEN"))
	}
	resolveCred := func(p *string, envName string) string {
		if p != nil {
			return *p
		}
		return os.Getenv(envName)
	}
	return &resolvedOptions{
		Port: port, Host: host, DataDir: dataDir, ConfigPath: configPath, AdminToken: adminToken,
		AdminUser:     resolveCred(opts.adminUser, "AIRU_ADMIN_USER"),
		AdminPassword: resolveCred(opts.adminPassword, "AIRU_ADMIN_PASSWORD"),
		SuperUser:     resolveCred(opts.superUser, "AIRU_SUPER_USER"),
		SuperPassword: resolveCred(opts.superPassword, "AIRU_SUPER_PASSWORD"),
		ClusterSecret: os.Getenv("AIRU_CLUSTER_SECRET"),
	}, nil
}

func supervisorForwardedArgs(argv []string) []string {
	out := make([]string, 0, len(argv))
	for _, a := range argv {
		if a == "--daemon" || a == "--worker" {
			continue
		}
		out = append(out, a)
	}
	return out
}

func main() {
	parsed, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数错误：%v\n", err)
		os.Exit(2)
	}
	if parsed.help {
		fmt.Print(helpText)
		return
	}
	if parsed.version {
		fmt.Printf("%s %s\n", util.ServiceName, util.Version)
		return
	}
	opts, err := resolveOptions(parsed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "参数错误：%v\n", err)
		os.Exit(2)
	}
	if parsed.backupPath != "" {
		if err := runBackup(opts.DataDir, parsed.backupPath); err != nil {
			fmt.Fprintf(os.Stderr, "备份失败：%v\n", err)
			os.Exit(1)
		}
		return
	}
	if parsed.restorePath != "" {
		if err := runRestore(opts.DataDir, parsed.restorePath, parsed.force); err != nil {
			fmt.Fprintf(os.Stderr, "恢复失败：%v\n", err)
			os.Exit(1)
		}
		return
	}
	if parsed.checkConfig {
		if err := runCheckConfig(opts.ConfigPath); err != nil {
			fmt.Fprintf(os.Stderr, "配置校验失败：%v\n", err)
			os.Exit(1)
		}
		return
	}
	if parsed.rekey {
		if err := runRekey(opts.ConfigPath, opts.DataDir); err != nil {
			fmt.Fprintf(os.Stderr, "重新加密失败：%v\n", err)
			os.Exit(1)
		}
		return
	}
	if parsed.resetPassword != "" {
		role := strings.ToLower(strings.TrimSpace(parsed.resetPassword))
		if role != "admin" && role != "superuser" && role != "super" {
			fmt.Fprintln(os.Stderr, "参数错误：--reset-password 角色只能是 admin 或 superuser")
			os.Exit(2)
		}
		am := app.NewAuthManager(app.Options{DataDir: opts.DataDir})
		username, password, rerr := am.ResetPasswordRandomByRole(role)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "重置密码失败：%v\n", rerr)
			os.Exit(1)
		}
		fmt.Printf("已重置 %s 账号 %s 的密码（已写入 %s，仅显示一次，请立即保存并登录）：\n%s\n", role, username, filepath.Join(opts.DataDir, app.AuthStateFile), password)
		return
	}
	if parsed.healthcheck {
		if err := runHealthcheck(opts.Host, opts.Port); err != nil {
			fmt.Fprintf(os.Stderr, "健康检查失败：%v\n", err)
			os.Exit(1)
		}
		fmt.Println("ok")
		return
	}
	if parsed.daemon && !parsed.worker {
		if opts.Port == 0 {
			fmt.Fprintln(os.Stderr, "参数错误：--daemon 模式不支持随机端口 0，请指定固定端口")
			os.Exit(2)
		}
		execPath, err := os.Executable()
		if err != nil {
			execPath = os.Args[0]
		}
		if abs, err := filepath.Abs(execPath); err == nil {
			execPath = abs
		}
		app.RunSupervisor(execPath, supervisorForwardedArgs(os.Args[1:]), opts.Host, opts.Port, opts.DataDir)
		return
	}
	gateway := app.NewGateway(app.Options{
		ConfigPath: opts.ConfigPath, DataDir: opts.DataDir, AdminToken: opts.AdminToken,
		AdminUser: opts.AdminUser, AdminPassword: opts.AdminPassword,
		SuperUser: opts.SuperUser, SuperPassword: opts.SuperPassword,
		ClusterSecret: opts.ClusterSecret, AutoBootstrapAuth: true,
		Role: "worker", Host: opts.Host, Port: opts.Port, ExitOnShutdown: true,
	})
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		grace := 8 * time.Second
		if gateway.Supervised {
			grace = 4 * time.Second
		}
		_ = gateway.Stop(strings.ToUpper(sig.String()), 0, grace)
	}()
	if _, err := gateway.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "启动失败：%v\n", err)
		os.Exit(1)
	}
	select {}
}

func runHealthcheck(host string, port int) error {
	probeHost := strings.TrimSpace(host)
	if probeHost == "" || probeHost == "0.0.0.0" || probeHost == "::" || probeHost == "[::]" {
		probeHost = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(probeHost, strconv.Itoa(port)) + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz 返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

func runCheckConfig(path string) error {
	if err := app.InitEncryptionForConfig(path); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%v", err)
	}
	cfg, err := config.ParseConfigJSON(data)
	if err != nil {
		return err
	}
	fmt.Printf("ok: %s（version=%d，模型 %d 个，服务实例 %d 个，数据源 %d 个，监听端口 %d 个）\n",
		path, cfg.Version, len(cfg.Models), len(cfg.Upstreams), len(cfg.Datasources), len(cfg.Listeners))
	return nil
}

type dataBackupFile struct {
	Version int               `json:"version"`
	Created int64             `json:"created"`
	Files   map[string]string `json:"files"` // relative path -> base64 content
}

func runRekey(configPath, dataDir string) error {
	if err := app.InitEncryptionForConfig(configPath); err != nil {
		return err
	}
	if !secretbox.Enabled() {
		return fmt.Errorf("静态加密未启用（config.encryption.enabled=false），无需 rekey")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败：%v", err)
	}
	cfg, err := config.ParseConfigJSONWithBase(data, filepath.Dir(configPath))
	if err != nil {
		return fmt.Errorf("解析配置文件失败：%v", err)
	}
	if err := config.SaveConfigAtomic(configPath, cfg); err != nil {
		return fmt.Errorf("写入配置文件失败：%v", err)
	}
	nKeys := 0
	if strings.TrimSpace(dataDir) != "" {
		if n, err := app.RekeyAPIKeys(dataDir); err != nil {
			return err
		} else {
			nKeys = n
		}
		if n, err := app.RekeyAuthState(dataDir); err != nil {
			return err
		} else if n > 0 {
			nKeys += 0
		}
	}
	fmt.Printf("已使用当前主密钥重新加密配置（%s）与 %d 个 API Key\n", configPath, nKeys)
	return nil
}

func runBackup(dataDir, outPath string) error {
	info, err := os.Stat(dataDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("数据目录不存在或不是目录：%s", dataDir)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
		return err
	}
	bak := dataBackupFile{Version: 1, Created: time.Now().UnixMilli(), Files: map[string]string{}}
	err = filepath.Walk(dataDir, func(path string, fi os.FileInfo, werr error) error {
		if werr != nil {
			return werr
		}
		if fi.IsDir() || !fi.Mode().IsRegular() {
			return nil
		}
		base := filepath.Base(path)
		if strings.Contains(base, ".tmp-") || strings.HasPrefix(base, ".tmp") || strings.HasSuffix(base, ".tmp") || strings.HasSuffix(base, ".restore-tmp") {
			return nil
		}
		rel, rerr := filepath.Rel(dataDir, path)
		if rerr != nil {
			return rerr
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		bak.Files[filepath.ToSlash(rel)] = base64.StdEncoding.EncodeToString(data)
		return nil
	})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(bak)
	if err != nil {
		return err
	}
	tmp := outPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, outPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(outPath, 0o600)
	fmt.Printf("已备份 %d 个文件到 %s\n", len(bak.Files), outPath)
	return nil
}

func runRestore(dataDir, inPath string, force bool) error {
	f, err := os.Open(inPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("不是有效的备份文件：%v", err)
	}
	defer gz.Close()
	raw, err := io.ReadAll(io.LimitReader(gz, 1024*1024*1024))
	if err != nil {
		return err
	}
	var bak dataBackupFile
	if err := json.Unmarshal(raw, &bak); err != nil || bak.Version != 1 {
		return fmt.Errorf("备份文件格式无效或版本不支持")
	}
	if st, err := os.Stat(dataDir); err == nil && st.IsDir() && !force {
		if entries, _ := os.ReadDir(dataDir); len(entries) > 0 {
			return fmt.Errorf("数据目录 %s 非空；如确认覆盖请加 --force", dataDir)
		}
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return err
	}
	for name, encoded := range bak.Files {
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("备份中包含非法路径：%s", name)
		}
		target := filepath.Join(dataDir, clean)
		relCheck, _ := filepath.Rel(dataDir, target)
		if relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("备份中包含越界路径：%s", name)
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fmt.Errorf("备份文件内容损坏：%s", name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		tmp := target + ".restore-tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		_ = os.Chmod(target, 0o600)
	}
	fmt.Printf("已从 %s 恢复 %d 个文件到 %s\n", inPath, len(bak.Files), dataDir)
	return nil
}

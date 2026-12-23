package ops

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type LaunchArgs struct {
	JVMArgs []string `json:"jvmArgs"`
	AppArgs []string `json:"appArgs"`
}

type ReadinessDescription struct {
	URL         string `json:"url"`
	Port        string `json:"port"`
	PortEnabled bool   `json:"portEnabled"`
}

func parseReadiness(value string) ReadinessDescription {
	fields := strings.Split(value, "\x00")
	if len(fields) < 4 {
		return ReadinessDescription{}
	}
	result := ReadinessDescription{Port: fields[1], PortEnabled: fields[2] == "true"}
	if parsed, err := url.Parse(fields[0]); err == nil && parsed.Host != "" {
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.Fragment = ""
		result.URL = parsed.String()
	}
	return result
}

type LaunchSettings struct {
	Java              string               `json:"java"`
	Jar               string               `json:"jar"`
	Defaults          LaunchArgs           `json:"defaults"`
	Args              LaunchArgs           `json:"args"`
	Customized        bool                 `json:"customized"`
	Check             ReadinessDescription `json:"check"`
	JarPathConfigured bool                 `json:"-"`
}

func (args LaunchArgs) validate() error {
	if args.JVMArgs == nil || args.AppArgs == nil {
		return fmt.Errorf("%w: 请同时提供 JVM 参数和应用参数列表", ErrInvalidInput)
	}
	if len(args.JVMArgs)+len(args.AppArgs) > 128 {
		return fmt.Errorf("%w: 启动参数最多 128 项", ErrInvalidInput)
	}
	total := 0
	for _, list := range [][]string{args.JVMArgs, args.AppArgs} {
		for _, arg := range list {
			if strings.TrimSpace(arg) == "" || strings.ContainsAny(arg, "\x00\r\n") {
				return fmt.Errorf("%w: 每项参数必须是非空的单行文本", ErrInvalidInput)
			}
			total += len(arg)
		}
	}
	if total > 32*1024 {
		return fmt.Errorf("%w: 启动参数总长度不能超过 32 KB", ErrInvalidInput)
	}
	wantsValue := false
	for _, arg := range args.JVMArgs {
		option, _, _ := strings.Cut(arg, "=")
		if strings.HasPrefix(arg, "@") || option == "-jar" || option == "-m" || option == "--module" {
			return fmt.Errorf("%w: JVM 参数不能指定模块、JAR 或参数文件", ErrInvalidInput)
		}
		if wantsValue {
			wantsValue = false
			continue
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
			return fmt.Errorf("%w: JVM 参数必须以 - 开头，且不能指定入口类、模块或 JAR", ErrInvalidInput)
		}
		switch arg {
		case "-cp", "-classpath", "--class-path", "-p", "--module-path", "--upgrade-module-path",
			"--add-modules", "--limit-modules", "--add-exports", "--add-opens", "--add-reads",
			"--patch-module", "--enable-native-access":
			wantsValue = true
		}
	}
	if wantsValue {
		return fmt.Errorf("%w: 最后一项 JVM 参数缺少值，请在下一行填写", ErrInvalidInput)
	}
	return nil
}

func (r *ScriptRunner) DescribeLaunch(parent context.Context, service Service) (LaunchSettings, error) {
	ctx, cancel := context.WithTimeout(parent, r.statusTimeout())
	defer cancel()
	cmd := r.command(ctx, service, "describe-launch")
	output := &limitedBuffer{limit: MaxCommandOutput}
	cmd.Stdout = output
	if err := cmd.Run(); err != nil || output.Truncated() {
		return LaunchSettings{}, fmt.Errorf("无法读取内置脚本的启动参数，请检查应用目录和配置")
	}
	encoded := output.String()
	fields := strings.Split(strings.TrimSuffix(encoded, "\x00"), "\x00")
	jarIndex, err := strconv.Atoi(fields[0])
	command := fields[1:]
	if err != nil || !strings.HasSuffix(encoded, "\x00") || jarIndex < 1 || jarIndex >= len(command)-1 || command[jarIndex] != "-jar" {
		return LaunchSettings{}, fmt.Errorf("内置脚本返回了无法识别的启动参数")
	}
	defaults := LaunchArgs{
		JVMArgs: append([]string{}, command[1:jarIndex]...),
		AppArgs: append([]string{}, command[jarIndex+2:]...),
	}
	settings := LaunchSettings{Java: command[0], Jar: command[jarIndex+1], Defaults: defaults, Args: defaults}
	check := r.command(ctx, service, "describe-readiness")
	checkOutput := &limitedBuffer{limit: 8192}
	check.Stdout = checkOutput
	if check.Run() == nil && !checkOutput.Truncated() {
		readiness := checkOutput.String()
		settings.Check = parseReadiness(readiness)
		fields := strings.SplitN(readiness, "\x00", 5)
		settings.JarPathConfigured = len(fields) == 5 && fields[3] == "true"
	}
	if service.LaunchArgs != nil {
		settings.Args = *service.LaunchArgs
		settings.Customized = true
	}
	return settings, nil
}

func (m *Manager) LaunchSettings(ctx context.Context, id string) (LaunchSettings, error) {
	service, exists := m.Service(id)
	if !exists {
		return LaunchSettings{}, ErrNotFound
	}
	if service.AppDir == "" {
		return LaunchSettings{}, fmt.Errorf("%w: 请先切换为内置管理", ErrConflict)
	}
	return m.runner.DescribeLaunch(ctx, service)
}

func (m *Manager) SetLaunchArgs(id string, args *LaunchArgs, save func(string, *LaunchArgs) error) error {
	service, release, err := m.reserveService(id)
	if err != nil {
		return err
	}
	defer release()
	if service.AppDir == "" {
		return fmt.Errorf("%w: 请先切换为内置管理", ErrConflict)
	}
	if err := save(id, args); err != nil {
		return err
	}
	if args != nil {
		args = &LaunchArgs{JVMArgs: slices.Clone(args.JVMArgs), AppArgs: slices.Clone(args.AppArgs)}
	}
	service.LaunchArgs = args
	m.replaceService(service)
	return nil
}

package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// OpenWorkspaceInTool opens dir on the machine running the caller.
func OpenWorkspaceInTool(ctx context.Context, tool, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, err := workspaceOpenCommand(ctx, runtime.GOOS, tool, dir)
	if err != nil {
		return err
	}
	cmd.Env = FilterPlatformSecretEnv(os.Environ())
	if cmd.Args[0] == "open" {
		// macOS open returns once Launch Services accepts or rejects the request.
		err = cmd.Run()
	} else if err = cmd.Start(); err == nil {
		// Desktop processes can outlive the HTTP request. Reap them when they exit.
		go cmd.Wait()
	}
	if err != nil {
		return fmt.Errorf("唤起 %s 失败: %w", tool, err)
	}
	return nil
}

func workspaceOpenCommand(ctx context.Context, platform, tool, dir string) (*exec.Cmd, error) {
	if platform != "darwin" && platform != "linux" {
		return nil, fmt.Errorf("当前操作系统 %s 暂不支持自动唤起本地工具，请复制路径手动打开", platform)
	}
	switch tool {
	case "vscode", "cursor":
		cli, app := "cursor", "Cursor"
		if tool == "vscode" {
			cli, app = "code", "Visual Studio Code"
		}
		cmd := exec.Command(cli, dir)
		if platform == "darwin" && cmd.Err != nil {
			return exec.CommandContext(ctx, "open", "-a", app, dir), nil
		}
		return cmd, nil
	case "terminal":
		if platform == "darwin" {
			return exec.CommandContext(ctx, "open", "-a", "Terminal", dir), nil
		}
		cmd := exec.Command("x-terminal-emulator", "--working-directory", dir)
		if cmd.Err == nil {
			return cmd, nil
		}
		return exec.Command("xdg-open", dir), nil
	case "finder":
		if platform == "darwin" {
			return exec.CommandContext(ctx, "open", dir), nil
		}
		return exec.Command("xdg-open", dir), nil
	default:
		return nil, fmt.Errorf("不支持的本地工具 %q", tool)
	}
}

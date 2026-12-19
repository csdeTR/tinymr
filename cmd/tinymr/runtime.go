package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/lowmem"
	"github.com/csdeTR/tinymr/internal/maintenance"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/mattn/go-isatty"
)

const exitConfig = 78

func stdinIsTerminal() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsCygwinTerminal(os.Stdin.Fd())
}

func resolveRuntimeMode(lowSet, low, noLowSet, noLow, maintenanceCommand bool) (lowmem.Decision, error) {
	input := lowmem.ResolveInput{
		LowFlagSet:         lowSet,
		LowFlag:            low,
		NoLowFlagSet:       noLowSet,
		NoLowFlag:          noLow,
		EnvValue:           os.Getenv("TINYMR_LOW_MEMORY"),
		EnvSet:             strings.TrimSpace(os.Getenv("TINYMR_LOW_MEMORY")) != "",
		AutoBelowThreshold: maintenanceCommand,
	}
	if !maintenanceCommand && stdinIsTerminal() {
		input.StdinTTY = true
		input.Ask = func(memory uint64) (bool, error) {
			fmt.Printf("检测到可用内存约 %d MB（低于 128 MB）。\n是否启用低占用模式？[Y/n]\n", memory>>20)
			fmt.Println("  Y（推荐）：密码哈希强度 64MiB 降至 16MiB、限制 Go 堆、ffmpeg 单线程、导入与上传串行")
			fmt.Println("  n：以标准模式运行，低内存环境下可能在初始化、登录或导入时被系统杀死")
			reader := bufio.NewReader(os.Stdin)
			line, err := reader.ReadString('\n')
			if err != nil && strings.TrimSpace(line) == "" {
				return false, err
			}
			answer := strings.ToLower(strings.TrimSpace(line))
			if answer == "" || answer == "y" || answer == "yes" {
				return true, nil
			}
			return false, nil
		}
	}
	decision, err := lowmem.Resolve(input)
	if err != nil {
		var explicit *lowmem.ExplicitModeError
		if errors.As(err, &explicit) {
			return decision, fmt.Errorf("%v\n  低占用模式：--low-memory 或 TINYMR_LOW_MEMORY=1\n  标准模式：--no-low-memory 或 TINYMR_LOW_MEMORY=0", err)
		}
		return decision, err
	}
	return decision, nil
}

func openRuntimeStore(ctx context.Context, path string, low bool) (*store.Store, settings.Settings, error) {
	st, err := store.OpenWithOptions(ctx, path, store.Options{LowMemory: low})
	if err != nil {
		return nil, settings.Settings{}, err
	}
	stored, err := settings.Load(ctx, st.DB)
	if err != nil {
		st.Close()
		return nil, settings.Settings{}, fmt.Errorf("load settings: %w", err)
	}
	if !low && stored.LowMemory.CompactSQLite {
		st.Close()
		st, err = store.OpenWithOptions(ctx, path, store.Options{LowMemory: true})
		if err != nil {
			return nil, settings.Settings{}, err
		}
		stored, err = settings.Load(ctx, st.DB)
		if err != nil {
			st.Close()
			return nil, settings.Settings{}, fmt.Errorf("reload settings: %w", err)
		}
	}
	return st, stored, nil
}

func handlePasswordBudget(ctx context.Context, st *store.Store, lowMode bool, stored settings.Settings) (auth.Params, error) {
	params := auth.DefaultParams
	if lowMode || stored.LowMemory.WeakPasswordHash {
		params = auth.WeakParams
	} else {
		return params, nil
	}
	audit, err := maintenance.AuditPasswordHashes(ctx, st, auth.WeakParams.Memory)
	if err != nil {
		return params, err
	}
	if audit.AdminOld {
		if !stdinIsTerminal() {
			return params, &exitError{code: exitConfig, err: fmt.Errorf(
				"现有登录信息使用 %d MiB 哈希，当前模式使用 %d MiB，无法验证。请先停止服务并执行 tinymr -reset-access，或关闭弱哈希后重启",
				audit.AdminMemory/1024, params.Memory/1024)}
		}
		reader := bufio.NewReader(os.Stdin)
		fmt.Printf("检测到现有登录信息使用了更强的哈希参数（%d MiB），当前模式为 %d MiB。\n请选择：\n", audit.AdminMemory/1024, params.Memory/1024)
		fmt.Println("  1) 重新设置管理员登录信息（同时清除收听密码），完成后继续启动")
		if lowMode {
			fmt.Println("  2) 退出，改用标准模式重新启动")
		} else {
			fmt.Println("  2) 关闭弱哈希，改用标准参数继续启动")
		}
		choice, err := readPrompt(reader, "选择 [1/2]：")
		if err != nil {
			return params, err
		}
		switch strings.TrimSpace(choice) {
		case "1":
			if err := resetCredentialsInteractive(ctx, st, reader); err != nil {
				return params, err
			}
			fmt.Println("管理员登录信息已重设，收听密码已清除。")
		case "2":
			if lowMode {
				return params, &exitError{code: exitConfig, err: errors.New("请移除 -low-memory 或设置 TINYMR_LOW_MEMORY=0 后重启")}
			}
			if err := maintenance.DisableWeakPasswordHash(ctx, st); err != nil {
				return params, err
			}
			params = auth.DefaultParams
			slog.Warn("weak password hash disabled after interactive choice")
		default:
			return params, errors.New("无效选择")
		}
	}
	if params.Memory == auth.WeakParams.Memory && audit.PlayOld && stored.PlayPasswordOn {
		if err := maintenance.DisablePlayPassword(ctx, st); err != nil {
			return params, err
		}
		slog.Warn("play password disabled because its hash exceeds the low-memory budget")
		fmt.Println("收听密码哈希超出当前内存预算，已自动关闭收听密码，请登录后重新设置。")
	}
	return params, nil
}

func resetCredentialsInteractive(ctx context.Context, st *store.Store, reader *bufio.Reader) error {
	existing, _, _ := st.AdminCredentials(ctx)
	if strings.TrimSpace(existing) == "" {
		existing = "admin"
	}
	username, err := readPrompt(reader, fmt.Sprintf("新用户名 [%s]：", existing))
	if err != nil {
		return err
	}
	if strings.TrimSpace(username) == "" {
		username = existing
	}
	username = strings.TrimSpace(username)
	if err := auth.ValidateUsername(username); err != nil {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		password, err := readPrompt(reader, "新密码（至少 8 位）：")
		if err != nil {
			return err
		}
		confirm, err := readPrompt(reader, "再次输入新密码：")
		if err != nil {
			return err
		}
		if password != confirm {
			fmt.Println("两次输入不一致，请重试。")
			continue
		}
		if err := auth.ValidatePassword(password); err != nil {
			fmt.Println(err.Error())
			continue
		}
		return maintenance.ResetCredentials(ctx, st, username, password, auth.WeakParams)
	}
	return errors.New("重设登录信息已取消")
}

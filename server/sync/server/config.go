package syncserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// ReadConfig selects the Pebble rules YAML for the requested server environment.
func ReadConfig(environment string) ([]byte, error) {
	path := os.Getenv("PEBBLE_SYNC_STREAMS_" + strings.ToUpper(environment))
	if path == "" {
		path = os.Getenv("PEBBLE_SYNC_STREAMS")
	}
	if path == "" {
		return nil, nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 环境的同步配置失败: %w", environment, err)
	}
	return content, nil
}

// Local configuration is submitted once, in the same way as a file-backed
// deployment. With no file, storage is API-managed.
func (s *Store) initializeConfig(ctx context.Context, logger *slog.Logger, input []byte) (rejected error, err error) {
	if input == nil {
		return nil, nil
	}
	config, err := s.stageConfig(ctx, input, false)
	if err != nil {
		var invalid *configValidationError
		if !errors.As(err, &invalid) || os.Getenv("PEBBLE_SYNC_CONFIG_EXIT_ON_ERROR") != "false" {
			return nil, fmt.Errorf("初始化同步复制失败: %w", err)
		}
		logger.Warn("同步配置校验失败", "error", invalid.Error())
		return invalid, s.cancelProcessingConfig(ctx)
	}
	plan, err := s.planForConfig(config, processing)
	if err != nil {
		return nil, err
	}
	for _, warning := range plan.Warnings {
		logger.Warn("同步配置提示", "warning", warning)
	}
	return nil, nil
}

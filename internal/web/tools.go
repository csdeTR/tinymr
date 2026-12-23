package web

import "context"

func ProbeTools(ctx context.Context, ffmpeg, ffprobe string) map[string]any {
	return map[string]any{
		"ffmpeg":  probeTool(ctx, ffmpeg),
		"ffprobe": probeTool(ctx, ffprobe),
	}
}

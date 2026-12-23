package importer

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"

	"go.kenn.io/kit/consolewindow"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

func sparkCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "spark", args...) //nolint:gosec // The importer fixes the Spark executable and passes arguments without a shell.
	consolewindow.Hide(cmd)
	return cmd
}

func sparkJSON(ctx context.Context, out any, args ...string) error {
	data, err := sparkCommand(ctx, append(args, "--json")...).Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &failure) == nil && failure.Error.Message != "" {
			return fmt.Errorf("spark %s: %s: %w", args[0], failure.Error.Message, err)
		}
		return fmt.Errorf("spark %s: %w", args[0], err)
	}
	if err := json.Unmarshal(data, out, json.MatchCaseInsensitiveNames(true)); err != nil {
		return fmt.Errorf("decode spark %s: %w", args[0], err)
	}
	return nil
}

type sparkAttachment struct {
	ID       int64
	Name     string
	MIMEType string `json:"mime_type"`
}

func (a sparkAttachment) store(ctx context.Context, dir string) (store.AttachmentWrite, error) {
	if a.ID == 0 {
		return store.AttachmentWrite{}, errors.New("missing attachment ID")
	}
	id := strconv.FormatInt(a.ID, 10)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := sparkCommand(ctx, "attachment", id, "--stream")
	// Only deliver EOF after a successful exit, so a partial stream cannot be published.
	r, w := io.Pipe()
	cmd.Stdout = w
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.CloseWithError(cmd.Run())
	}()
	path, hash, size, err := export.StoreAttachmentStream(ctx, dir, r, 0)
	_ = r.Close()
	cancel()
	<-done
	if err != nil {
		return store.AttachmentWrite{}, fmt.Errorf("spark attachment %s: %w", id, err)
	}
	return store.AttachmentWrite{
		Filename: textutil.ReplaceNUL(a.Name), MIMEType: textutil.ReplaceNUL(a.MIMEType),
		SourceAttachmentID: id, SourcePartKey: id,
		StoragePath: path, ContentHash: hash, Size: size,
	}, nil
}

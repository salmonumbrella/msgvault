package daemonclient

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"go.kenn.io/msgvault/internal/store"
)

func (c *Client) ImportPeopleFile(ctx context.Context, format, name string, preview bool, token string, file io.ReaderAt, size int64) (*store.PersonImport, error) {
	opts := recorderUploadOptions{query: map[string]any{"format": format, "file_name": name, "dry_run": preview, "preview_token": token}, mediaType: "application/octet-stream"}
	return uploadFile(ctx, c, "/api/v1/people/imports", opts, file, size, func(resp *http.Response) (*store.PersonImport, error) {
		if resp.StatusCode == http.StatusNotFound {
			return nil, errors.New("this server can't import contact files yet. Update the daemon and try again")
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			return nil, HandleErrorResponse(resp)
		}
		var report store.PersonImport
		if err := json.UnmarshalRead(resp.Body, &report); err != nil {
			return nil, err
		}
		return &report, nil
	})
}

// uploadFile reopens the same range for each daemon gate or rate-limit retry.
func uploadFile[T any](ctx context.Context, c *Client, path string, options runtime.RequestOptions, file io.ReaderAt, size int64, decode func(*http.Response) (T, error)) (T, error) {
	client, err := c.GeneratedClient()
	if err != nil {
		var zero T
		return zero, err
	}
	return retryRecorder(ctx, c, func() (*http.Response, error) {
		req, err := client.APIClient().CreateRequest(ctx, runtime.RequestOptionsParameters{RequestURL: client.APIClient().GetBaseURL() + path, Method: http.MethodPost, Options: options})
		if err != nil {
			return nil, err
		}
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(io.NewSectionReader(file, 0, size)), nil
		}
		req.Body, _ = req.GetBody()
		req.ContentLength = size
		return doRequestWithRootContext(c.requestContext(), httpClientWithoutTimeout(c.httpClient), req, maxErrorBodyBytes, c.credential)
	}, decode)
}

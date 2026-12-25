package runtime

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

func (e *Engine) Logs(ctx context.Context, id string, follow bool, tail int) (*LogStream, error) {
	if tail <= 0 {
		tail = 200
	}
	query := url.Values{}
	query.Set("stdout", "1")
	query.Set("stderr", "1")
	if follow {
		query.Set("follow", "1")
	} else {
		query.Set("follow", "0")
	}
	query.Set("timestamps", "0")
	query.Set("tail", strconv.Itoa(tail))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, e.endpoint(containerAPIPath(id, "logs"), query), nil)
	if err != nil {
		return nil, &Error{Code: "failed", Message: "could not build engine logs request: " + err.Error()}
	}
	response, err := e.Client.Do(request)
	if err != nil {
		return nil, e.transportError(http.MethodGet, containerAPIPath(id, "logs"), ctx, err)
	}
	if response.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		_ = response.Body.Close()
		return nil, engineHTTPError(http.MethodGet, containerAPIPath(id, "logs"), response.StatusCode, body)
	}

	stdoutReader, stdoutWriter := io.Pipe()
	stderrReader, stderrWriter := io.Pipe()
	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		defer close(waitDone)
		copyErr := demultiplexLogs(response.Body, stdoutWriter, stderrWriter)
		if copyErr != nil {
			_ = stdoutWriter.CloseWithError(copyErr)
			_ = stderrWriter.CloseWithError(copyErr)
		} else {
			_ = stdoutWriter.Close()
			_ = stderrWriter.Close()
		}
		closeErr := response.Body.Close()
		if copyErr != nil {
			waitErr = copyErr
		} else {
			waitErr = closeErr
		}
	}()
	return &LogStream{
		Stdout: stdoutReader,
		Stderr: stderrReader,
		WaitFn: func() error {
			<-waitDone
			return waitErr
		},
		CloseFn: func() error {
			err := response.Body.Close()
			_ = stdoutReader.Close()
			_ = stderrReader.Close()
			return err
		},
	}, nil
}

func multiplexHeader(header []byte) bool {
	if len(header) != 8 || (header[0] != 1 && header[0] != 2) {
		return false
	}
	if header[1] != 0 || header[2] != 0 || header[3] != 0 {
		return false
	}
	size := binary.BigEndian.Uint32(header[4:8])
	return size <= 64<<20
}

func demultiplexLogs(body io.Reader, stdout, stderr *io.PipeWriter) error {
	reader := bufio.NewReader(body)
	prefix, err := reader.Peek(8)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return err
	}
	if len(prefix) < 8 || !multiplexHeader(prefix) {
		if _, err := io.Copy(stdout, reader); err != nil {
			return err
		}
		return nil
	}
	header := make([]byte, 8)
	for {
		if _, err := io.ReadFull(reader, header); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		if !multiplexHeader(header) {
			return fmt.Errorf("invalid engine log frame")
		}
		size := int64(binary.BigEndian.Uint32(header[4:8]))
		target := stdout
		if header[0] == 2 {
			target = stderr
		}
		if size == 0 {
			continue
		}
		if _, err := io.CopyN(target, reader, size); err != nil {
			return err
		}
	}
}

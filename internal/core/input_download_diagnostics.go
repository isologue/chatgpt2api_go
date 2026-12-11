package core

import (
	"io"
	"time"
)

// 仅保存主机名与阶段数据，不记录带签名的 URL、查询参数和访问凭据。
type InputDownloadDiagnostics struct {
	Host       string    `json:"host"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS float64   `json:"duration_ms"`
	QueueMS    float64   `json:"queue_ms"`
	HeadersMS  float64   `json:"headers_ms"`
	ReadMS     float64   `json:"read_ms"`
	Bytes      int64     `json:"bytes"`
	HTTPStatus int       `json:"http_status,omitempty"`
	Redirects  int       `json:"redirects"`
	Phase      string    `json:"phase"`
	ErrorCode  string    `json:"error_code,omitempty"`
}

type inputDownloadReader struct {
	io.Reader
	bytes *int64
}

func (r inputDownloadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	*r.bytes += int64(n)
	return n, err
}

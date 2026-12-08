package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/wsw/codex-gateway/internal/egress"
	"github.com/wsw/codex-gateway/internal/httpx"
)

// Only the configured public API base can select in-process dispatch. Neither
// the incoming Host header nor DNS aliases establish a gateway's identity.
func (s *Server) localSupplierBase(version string) string {
	if s.config.PublicURL == nil {
		return ""
	}
	raw := strings.TrimRight(s.config.PublicURL.String(), "/") + "/" + version
	base, ok := egress.SupplierBaseURL(raw, version)
	if !ok {
		return ""
	}
	return base.String()
}

type supplierChainKey struct{}
type sellerQuotaHopKey struct{}

// Only localSupplierTransport can attach this authorization to an inner
// request. Manual loopbacks continue to authenticate their own bearer key.
type sellerQuotaHop struct{ buyer, subscription, account, provider string }

func supplierChain(ctx context.Context) []string {
	chain, _ := ctx.Value(supplierChainKey{}).([]string)
	return chain
}

// The caller builds only native API paths, relative to the configured base.
// The new request carries cancellation and the local chain, never the outer
// caller's identity, request ID or accounting context.
type localSupplierTransport struct {
	handler  http.Handler
	account  string
	quotaHop *sellerQuotaHop
}

func (t localSupplierTransport) RoundTrip(out *http.Request) (*http.Response, error) {
	if err := out.Context().Err(); err != nil {
		if out.Body != nil {
			_ = out.Body.Close()
		}
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	chain := append(slices.Clone(supplierChain(out.Context())), t.account)
	ctx = context.WithValue(ctx, supplierChainKey{}, chain)
	if t.quotaHop != nil {
		ctx = context.WithValue(ctx, sellerQuotaHopKey{}, *t.quotaHop)
	}
	req := out.Clone(ctx)
	req.RequestURI = req.URL.RequestURI()
	req.RemoteAddr = "127.0.0.1:0"
	reader, writer := io.Pipe()
	stopCancel := context.AfterFunc(out.Context(), func() {
		cancel()
		_ = reader.CloseWithError(out.Context().Err())
	})
	response := make(chan *http.Response, 1)
	done := make(chan struct{})
	w := &supplierResponseWriter{header: make(http.Header), body: writer, send: func(status int, header http.Header) {
		// ForwardSupplier records Request-Id as the outer usage row's upstream
		// request. Link to this gateway hop even when its own provider has an ID.
		if t.quotaHop != nil {
			header.Set("Request-Id", header.Get(httpx.RequestIDHeader))
		}
		response <- &http.Response{StatusCode: status, Header: header, Body: localSupplierBody{reader, cancel, done}, ContentLength: -1, Request: out}
	}}
	go func() {
		defer close(done)
		defer stopCancel()
		defer cancel()
		defer close(response)
		defer func() {
			// Recover middleware re-panics on a deliberately truncated stream.
			if recover() != nil {
				_ = writer.CloseWithError(io.ErrUnexpectedEOF)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = writer.Close()
		}()
		if req.Body != nil {
			defer req.Body.Close()
		}
		// The request has reached the gateway. A transport error from here
		// onwards must not be retried as an undelivered egress request.
		if trace := httptrace.ContextClientTrace(out.Context()); trace != nil && trace.WroteRequest != nil {
			trace.WroteRequest(httptrace.WroteRequestInfo{})
		}
		t.handler.ServeHTTP(w, req)
	}()
	timer := time.NewTimer(supplierResponseHeaderTimeout)
	defer timer.Stop()
	select {
	case res := <-response:
		if res == nil {
			_ = reader.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return res, nil
	case <-timer.C:
		cancel()
		_ = reader.Close()
		<-done
		return nil, context.DeadlineExceeded
	case <-out.Context().Done():
		cancel()
		_ = reader.Close()
		<-done
		return nil, out.Context().Err()
	}
}

// Closing a partially consumed response also stops the inner upstream request.
type localSupplierBody struct {
	*io.PipeReader
	cancel context.CancelFunc
	done   <-chan struct{}
}

func (b localSupplierBody) Close() error {
	b.cancel()
	err := b.PipeReader.Close()
	<-b.done
	return err
}

type supplierResponseWriter struct {
	header http.Header
	body   *io.PipeWriter
	send   func(int, http.Header)
}

func (w *supplierResponseWriter) Header() http.Header { return w.header }

func (w *supplierResponseWriter) WriteHeader(status int) {
	if w.send != nil {
		w.send(status, w.header.Clone())
		w.send = nil
	}
}

func (w *supplierResponseWriter) Write(data []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(data)
}

func (w *supplierResponseWriter) Flush() { w.WriteHeader(http.StatusOK) }

func (s *Server) localSupplierClient(id string, base *url.URL, version string) (*http.Client, bool) {
	if base.String() != s.localSupplierBase(version) {
		return nil, false
	}
	// Strip the public mount prefix for the gateway's native route mux.
	base.Path = "/" + version
	return supplierHTTP(localSupplierTransport{handler: s.Handler(), account: id}), true
}

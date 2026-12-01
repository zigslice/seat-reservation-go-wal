package service

import (
	"bufio"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"
	"net/http"
	"strconv"
)

// FastHandler changes the HTTP engine, not seat state or transaction semantics.
// The same Store, WAL, lock validation and fallback API are shared with net/http.
func (s *Service) FastHandler() fasthttp.RequestHandler {
	fallback := fasthttpadaptor.NewFastHTTPHandler(s.Handler)
	return func(ctx *fasthttp.RequestCtx) {
		path := string(ctx.Path())
		if ctx.IsGet() {
			switch path {
			case "/status":
				ctx.SetContentType("text/html; charset=utf-8")
				ctx.Response.SetBodyRaw(statusBody)
				return
			case "/api/v1/list":
				raw := ctx.QueryArgs().Peek("sample")
				if len(raw) == 0 {
					// fasthttp's net/http adaptor buffers entire responses.
					// Stream the existing full-list handler through a bounded pipe instead.
					request, _ := http.NewRequest("GET", "http://localhost/api/v1/list?"+string(ctx.QueryArgs().QueryString()), nil)
					ctx.SetContentType("application/json")
					ctx.SetBodyStreamWriter(func(w *bufio.Writer) {
						s.ServeHTTP(&streamResponseWriter{writer: w, header: make(http.Header)}, request)
					})
					return
				}
				n, e := strconv.Atoi(string(raw))
				if e != nil || n < 1 || n > 65536 {
					ctx.Error("sample must be 1..65536", 400)
					return
				}
				s.store.Mu.Lock()
				ids := s.store.Sample(n)
				s.store.Mu.Unlock()
				b := ctx.Response.Body()[:0]
				b = append(b, '[')
				for i, id := range ids {
					if i > 0 {
						b = append(b, ',')
					}
					b = strconv.AppendUint(b, uint64(id), 10)
				}
				b = append(b, ']')
				ctx.SetContentType("application/json")
				ctx.Response.SetBody(b)
				return
			}
		} else if ctx.IsPost() && path == "/api/v1/lock" {
			if len(ctx.PostBody()) > 2048 {
				ctx.Error("request body too large", 413)
				return
			}
			number, name, hasUser := decodeLockBytes(ctx.PostBody())
			code, body := lockValues(s.store, number, name, hasUser, ctx.Response.Body())
			ctx.SetContentType("application/json")
			ctx.SetStatusCode(code)
			ctx.Response.SetBody(body)
			return
		}
		fallback(ctx)
	}
}

type streamResponseWriter struct {
	writer *bufio.Writer
	header http.Header
}

func (w *streamResponseWriter) Header() http.Header         { return w.header }
func (w *streamResponseWriter) WriteHeader(code int)        {}
func (w *streamResponseWriter) Write(b []byte) (int, error) { return w.writer.Write(b) }

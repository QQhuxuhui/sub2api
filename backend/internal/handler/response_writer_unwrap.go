package handler

import "net/http"

// Unwrap lets http.ResponseController reach the connection through the
// gptniubi writer wrappers (read/write deadlines, full duplex). Upstream's
// video_read upload timeout sets the read deadline this way through the
// ops capture writer; without these the deadline never reaches the
// connection and a stalled upload holds the request forever. Methods the
// wrappers implement themselves (Write, Flush, ...) are still found first.

func (w *openAIStreamPreludeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *geminiStreamPreludeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *identityResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

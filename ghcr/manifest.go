package ghcr

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/docker/oci"
	"github.com/docker/oci/ociserver"
)

const indexNotAccepted = `{"errors":[{"code":"MANIFEST_UNKNOWN","message":"OCI index found, but Accept header does not support OCI indexes"}]}`

func serveManifest(next http.Handler, w http.ResponseWriter, req *http.Request) {
	reply := &manifestResponse{ResponseWriter: w}
	next.ServeHTTP(reply, req)
	if reply.pending406 {
		w.WriteHeader(http.StatusNotAcceptable)
	}
}

// manifestResponse translates only the upstream OCI-index negotiation
// error. The OCI server writes that error in one JSON write; successful
// responses and other errors pass through without buffering.
type manifestResponse struct {
	http.ResponseWriter
	pending406 bool
}

func (w *manifestResponse) WriteHeader(status int) {
	if status == http.StatusNotAcceptable {
		w.pending406 = true
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *manifestResponse) Write(p []byte) (int, error) {
	if !w.pending406 {
		return w.ResponseWriter.Write(p)
	}
	w.pending406 = false
	if !isIndexNegotiationError(p) {
		w.ResponseWriter.WriteHeader(http.StatusNotAcceptable)
		return w.ResponseWriter.Write(p)
	}
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(http.StatusNotFound)
	if _, err := io.WriteString(w.ResponseWriter, indexNotAccepted); err != nil {
		return 0, err
	}
	return len(p), nil
}

func isIndexNegotiationError(p []byte) bool {
	var reply struct {
		Errors []ociserver.OCIError `json:"errors"`
	}
	if json.Unmarshal(p, &reply) != nil || len(reply.Errors) != 1 {
		return false
	}
	want := ociserver.ErrNotAcceptable(oci.MediaTypeImageIndex)
	return reply.Errors[0].Code == want.Code && reply.Errors[0].Message == want.Message
}

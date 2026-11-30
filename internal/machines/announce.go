package machines

import (
	"log/slog"
	"net/http"
)

// AnnouncePath is where a USB stick's boot image tells Lanvoy it has
// started, as boot/mkosi.extra/usr/lib/lanvoy-boot/announce calls it.
const AnnouncePath = "/boot/announce"

// AnnounceHandler answers a stick's boot image: 202 when Lanvoy accepts the
// stick and reaches its image, 403 with the reason the image shows when it
// refuses it. The token is the stick's only credential; nobody signs in.
func (s *Service) AnnounceHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "a stick's boot image posts its token", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		token := r.PostFormValue("token")
		if token == "" {
			http.Error(w, "a stick's boot image posts its token", http.StatusBadRequest)
			return
		}
		refusal, err := s.Announce(r.Context(), token)
		if err != nil {
			slog.Error("a USB stick's boot image told Lanvoy it started", "error", err)
			http.Error(w, "Lanvoy could not answer; it tries again", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if refusal != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(refusal))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("accepted"))
	})
}

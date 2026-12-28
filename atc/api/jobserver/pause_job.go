package jobserver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/atc"
	"github.com/concourse/concourse/v8/atc/api/accessor"
	"github.com/concourse/concourse/v8/atc/db"
	"github.com/tedsuo/rata"
)

func (s *Server) PauseJob(pipeline db.Pipeline) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger := s.logger.Session("pause-job")
		jobName := rata.Param(r, "job_name")

		job, found, err := pipeline.Job(jobName)
		if err != nil {
			logger.Error("failed-to-get-job", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		acc := accessor.GetAccessor(r)
		user := acc.UserInfo().DisplayUserId

		// The body is optional: a plain pause has none.
		var reqBody atc.PauseJobRequestBody
		err = json.NewDecoder(r.Body).Decode(&reqBody)
		if err != nil && !errors.Is(err, io.EOF) {
			logger.Info("malformed-request", lager.Data{"error": err.Error()})
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		err = job.Pause(user, reqBody.PauseComment)
		if err != nil {
			logger.Error("failed-to-pause-job", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
	})
}

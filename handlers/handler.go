package handlers

import (
	"dataverification/common"
	dao "dataverification/dao"
	"fmt"
	"net/http"
	"time"
)

type Handler struct {
	Service dao.MongoDBInstance
}

func NewHandlers(service dao.MongoDBInstance) *Handler {
	return &Handler{Service: service}
}
func (h *Handler) VerifyConnectedSellers(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	startStr := query.Get("start_date")
	endStr := query.Get("end_date")

	var startDate, endDate time.Time
	if startStr == "" && endStr == "" {
		startDate, endDate = DefaultWindow(time.Now())
	} else {
		startDate = common.ParseDate(startStr)
		endDate = common.ParseDate(endStr).AddDate(0, 0, 1)
	}

	go func() { _ = RunAndNotify(h.Service, startDate, endDate) }()

	w.WriteHeader(http.StatusAccepted)
	w.Write([]byte("Verification started. Findings will be written to " + h.Service.Store.String() + " and notified on Slack."))
}

// DefaultWindow is yesterday as a UTC day: [yesterday 00:00, today 00:00).
func DefaultWindow(now time.Time) (time.Time, time.Time) {
	now = now.UTC()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return todayStart.AddDate(0, 0, -1), todayStart
}

// RunAndNotify runs the verification and reports the outcome on Slack.
func RunAndNotify(service dao.MongoDBInstance, startDate, endDate time.Time) error {
	day := startDate.Format("02-Jan-2006")
	sum, err := service.VerifySellers(startDate, endDate)
	if err != nil {
		common.SendSlackMessage(fmt.Sprintf("Sales data verification FAILED for %s after %d of %d sellers (%s): %s",
			day, sum.Written, sum.Sellers, sum.Duration.Round(time.Second), err))
		return err
	}
	common.SendSlackMessage(fmt.Sprintf("Sales data verification completed for %s: %d sellers checked, %d with findings, in %s. Results in %s.",
		day, sum.Sellers, sum.WithFindings, sum.Duration.Round(time.Second), service.Store.String()))
	return nil
}

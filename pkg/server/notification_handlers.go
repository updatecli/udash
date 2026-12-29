package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/model"
	"github.com/updatecli/udash/pkg/notification"
)

// NotificationRuleRequest is the body creating or replacing a notification rule.
type NotificationRuleRequest struct {
	// Name identifies the rule. It must be unique, including among the rules of the configuration file.
	Name string `json:"name"`
	// Kind is what the rule tells about, "pullrequest" or "digest".
	Kind string `json:"kind"`
	// Channels lists the names of the channels to tell, which the configuration file defines.
	Channels []string `json:"channels"`
	// Recipients lists the email addresses that replace those of the email channels.
	Recipients []string `json:"recipients,omitempty"`
	// Spec holds the settings of the kind, the same ones as in the configuration file.
	Spec map[string]any `json:"spec,omitempty"`
}

// notificationHandlers serves the notification rules. The options are only read: the API
// never changes what the configuration file defines.
type notificationHandlers struct {
	options notification.Options
}

// registerNotificationRoutes wires the notification endpoints, which always require
// authentication: a rule can send emails to anybody.
func registerNotificationRoutes(api gin.IRouter, auth gin.HandlerFunc, options notification.Options) {
	h := notificationHandlers{options: options}

	// They require signing in, since an API token is meant for publishing: a leaked one must
	// not send the notifications somewhere else.
	notifications := api.Group("/notifications", auth, rejectTokenAuth(), requirePermission(PermissionAdmin))

	notifications.GET("/channels", h.ListNotificationChannels)
	notifications.GET("/rules", h.ListNotificationRules)
	notifications.POST("/rules", h.CreateNotificationRule)
	notifications.PUT("/rules/:id", h.UpdateNotificationRule)
	notifications.DELETE("/rules/:id", h.DeleteNotificationRule)
}

// ListNotificationChannels lists the channels the rules can use.
//
// @Summary List notification channels
// @Description List the channels the configuration file defines, without their settings. Administrators only.
// @Tags Notifications
// @Produce json
// @Success 200 {array} model.NotificationChannel
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Security BearerAuth
// @Router /api/v1beta1/notifications/channels [get]
func (h notificationHandlers) ListNotificationChannels(c *gin.Context) {
	c.JSON(http.StatusOK, h.options.ListChannels())
}

// ListNotificationRules lists the notification rules.
//
// @Summary List notification rules
// @Description List the rules of the configuration file, which are read-only and have no id, then the ones managed from the API. A rule with an error is not evaluated. Administrators only.
// @Tags Notifications
// @Produce json
// @Success 200 {array} model.NotificationRule
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Security BearerAuth
// @Router /api/v1beta1/notifications/rules [get]
func (h notificationHandlers) ListNotificationRules(c *gin.Context) {
	rules, err := h.options.ListRules(c.Request.Context())
	if err != nil {
		respondWithNotificationError(c, err)
		return
	}
	c.JSON(http.StatusOK, rules)
}

// CreateNotificationRule creates a notification rule.
//
// @Summary Create a notification rule
// @Description Create a rule. It applies from the next evaluation, without a restart, and does not send what it already matches by then. Administrators only.
// @Tags Notifications
// @Accept json
// @Produce json
// @Param request body NotificationRuleRequest true "rule to create"
// @Success 201 {object} model.NotificationRule
// @Failure 400 {object} DefaultResponseModel
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Failure 409 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Security BearerAuth
// @Router /api/v1beta1/notifications/rules [post]
func (h notificationHandlers) CreateNotificationRule(c *gin.Context) {
	rule, ok := h.bindRule(c)
	if !ok {
		return
	}
	if principal, ok := principalFromContext(c); ok {
		rule.CreatedBy = principal.Subject
	}

	created, err := database.InsertNotificationRule(c.Request.Context(), rule)
	if err != nil {
		respondWithNotificationError(c, err)
		return
	}
	logNotificationChange(c, "created", *created.ID)
	c.JSON(http.StatusCreated, created)
}

// UpdateNotificationRule replaces a notification rule.
//
// @Summary Replace a notification rule
// @Description Replace the settings of a rule managed from the API. Unless only the name changed, the rule does not send what it already matches at the next evaluation. Administrators only.
// @Tags Notifications
// @Accept json
// @Produce json
// @Param id path string true "rule id"
// @Param request body NotificationRuleRequest true "new settings"
// @Success 200 {object} model.NotificationRule
// @Failure 400 {object} DefaultResponseModel
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Failure 404 {object} DefaultResponseModel
// @Failure 409 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Security BearerAuth
// @Router /api/v1beta1/notifications/rules/{id} [put]
func (h notificationHandlers) UpdateNotificationRule(c *gin.Context) {
	id, ok := notificationRuleID(c)
	if !ok {
		return
	}
	rule, ok := h.bindRule(c)
	if !ok {
		return
	}

	updated, err := database.UpdateNotificationRule(c.Request.Context(), id, rule)
	if err != nil {
		respondWithNotificationError(c, err)
		return
	}
	logNotificationChange(c, "updated", id)
	c.JSON(http.StatusOK, updated)
}

// DeleteNotificationRule deletes a notification rule.
//
// @Summary Delete a notification rule
// @Description Delete a rule managed from the API, along with the record of its messages. Administrators only.
// @Tags Notifications
// @Produce json
// @Param id path string true "rule id"
// @Success 200 {object} DefaultResponseModel
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Failure 404 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Security BearerAuth
// @Router /api/v1beta1/notifications/rules/{id} [delete]
func (h notificationHandlers) DeleteNotificationRule(c *gin.Context) {
	id, ok := notificationRuleID(c)
	if !ok {
		return
	}
	if err := database.DeleteNotificationRule(c.Request.Context(), id); err != nil {
		respondWithNotificationError(c, err)
		return
	}
	logNotificationChange(c, "deleted", id)
	c.JSON(http.StatusOK, DefaultResponseModel{Message: "notification rule successfully deleted"})
}

// bindRule reads and checks the rule of a request. It answers the request and returns false
// when the rule cannot be used.
func (h notificationHandlers) bindRule(c *gin.Context) (model.NotificationRule, bool) {
	request := NotificationRuleRequest{}
	// A misspelled setting, or a filter out of its spec, must not be silently ignored: the
	// rule would send everything.
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&request)
	if err == nil && !errors.Is(decoder.Decode(&struct{}{}), io.EOF) {
		err = errors.New("unexpected content after the rule")
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{Err: ErrInvalidNotificationRule + ": " + err.Error()})
		return model.NotificationRule{}, false
	}

	rule := model.NotificationRule{
		Name:       request.Name,
		Kind:       request.Kind,
		Channels:   request.Channels,
		Recipients: request.Recipients,
		Spec:       request.Spec,
	}
	if err := h.options.CheckRule(rule); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, notification.ErrConfigRule) {
			status = http.StatusConflict
		}
		c.JSON(status, DefaultResponseModel{Err: err.Error()})
		return model.NotificationRule{}, false
	}
	return rule, true
}

// notificationRuleID reads the id of a request. It answers the request and returns false
// when there is none.
func notificationRuleID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusNotFound, DefaultResponseModel{Err: ErrNotificationRuleNotFound})
		return uuid.UUID{}, false
	}
	return id, true
}

func respondWithNotificationError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, database.ErrNotificationRuleNotFound):
		c.JSON(http.StatusNotFound, DefaultResponseModel{Err: ErrNotificationRuleNotFound})
	case errors.Is(err, database.ErrNotificationRuleExists), errors.Is(err, database.ErrTooManyNotificationRules):
		c.JSON(http.StatusConflict, DefaultResponseModel{Err: err.Error()})
	default:
		logrus.Errorf("notification rules: %s", err)
		respondWithError(c, err)
	}
}

// logNotificationChange tells who changed a rule, since it decides who gets the messages.
func logNotificationChange(c *gin.Context, action string, id uuid.UUID) {
	principal, _ := principalFromContext(c)
	logrus.Infof("notification rule %s %s by %q", id, action, principal.Subject)
}

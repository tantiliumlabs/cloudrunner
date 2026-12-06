package middleware

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
	apperrors "github.com/tantiliumlabs/cloudrunner/services/auth-service/pkg/errors"
	"go.uber.org/zap"
)

type ErrorHandler struct {
	logger *zap.Logger
}

func NewErrorHandler(logger *zap.Logger) *ErrorHandler {
	return &ErrorHandler{logger: logger}
}

type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details string `json:"details,omitempty"`
}

// HandleError converts errors to appropriate HTTP responses
func (handler *ErrorHandler) HandleError(httpResponseWriter http.ResponseWriter, err error) {
	var status int
	var response ErrorResponse

	// Check for domain errors
	var domainErr *apperrors.DomainError
	if errors.As(err, &domainErr) {
		status, response = handler.mapDomainError(domainErr)
	} else if errors.Is(err, ports.ErrUserNotFound) {
		status = http.StatusNotFound
		response = ErrorResponse{
			Code:    "USER_NOT_FOUND",
			Message: "User not found",
		}
	} else if errors.Is(err, ports.ErrSessionNotFound) {
		status = http.StatusNotFound
		response = ErrorResponse{
			Code:    "SESSION_NOT_FOUND",
			Message: "Session not found",
		}
	} else if errors.Is(err, ports.ErrAPIKeyNotFound) {
		status = http.StatusNotFound
		response = ErrorResponse{
			Code:    "API_KEY_NOT_FOUND",
			Message: "API key not found",
		}
	} else if errors.Is(err, ports.ErrInvalidToken) {
		status = http.StatusUnauthorized
		response = ErrorResponse{
			Code:    "INVALID_TOKEN",
			Message: "Invalid token",
		}
	} else if errors.Is(err, ports.ErrTokenExpired) {
		status = http.StatusUnauthorized
		response = ErrorResponse{
			Code:    "TOKEN_EXPIRED",
			Message: "Token has expired",
		}
	} else if errors.Is(err, ports.ErrTokenRevoked) {
		status = http.StatusUnauthorized
		response = ErrorResponse{
			Code:    "TOKEN_REVOKED",
			Message: "Token has been revoked",
		}
	} else if errors.Is(err, ports.ErrAlreadyExists) {
		status = http.StatusConflict
		response = ErrorResponse{
			Code:    "ALREADY_EXISTS",
			Message: "Resource already exists",
		}
	} else {
		// Unknown error - log it and return generic error
		handler.logger.Error("unhandled error", zap.Error(err))
		status = http.StatusInternalServerError
		response = ErrorResponse{
			Code:    "INTERNAL_ERROR",
			Message: "An internal error occurred",
		}
	}

	httpResponseWriter.Header().Set("Content-Type", "application/json")
	httpResponseWriter.WriteHeader(status)
	_ = json.NewEncoder(httpResponseWriter).Encode(response)
}

func (handler *ErrorHandler) mapDomainError(err *apperrors.DomainError) (int, ErrorResponse) {
	var status int

	switch err.Code {
	case apperrors.CodeNotFound:
		status = http.StatusNotFound
	case apperrors.CodeAlreadyExists:
		status = http.StatusConflict
	case apperrors.CodeInvalidInput:
		status = http.StatusBadRequest
	case apperrors.CodeUnauthorized, apperrors.CodeInvalidCredentials:
		status = http.StatusUnauthorized
	case apperrors.CodeForbidden:
		status = http.StatusForbidden
	case apperrors.CodeTokenExpired, apperrors.CodeTokenRevoked:
		status = http.StatusUnauthorized
	default:
		status = http.StatusInternalServerError
	}

	return status, ErrorResponse{
		Code:    err.Code,
		Message: err.Message,
	}
}

// RecoverPanic recovers from panics and returns error response
func (handler *ErrorHandler) RecoverPanic(nextHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(httpResponseWriter http.ResponseWriter, httpRequest *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				handler.logger.Error("panic recovered",
					zap.Any("error", recovered),
					zap.String("path", httpRequest.URL.Path),
				)

				httpResponseWriter.Header().Set("Content-Type", "application/json")
				httpResponseWriter.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(httpResponseWriter).Encode(ErrorResponse{
					Code:    "PANIC",
					Message: "An unexpected error occurred",
				})
			}
		}()

		nextHandler.ServeHTTP(httpResponseWriter, httpRequest)
	})
}

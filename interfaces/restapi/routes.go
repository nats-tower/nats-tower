package restapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/nats-tower/nats-tower/interfaces/restapi/utils"
	"github.com/nats-tower/nats-tower/natsauth"
)

type buildInfoAPI struct {
	GoVersion string `json:"go_version"`
	Settings  []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"settings"`
}

// apiTokenRequestKey is the request store key under which a validated API
// token record is kept so inner route middlewares can reuse it.
const apiTokenRequestKey = "natsTowerAPIToken"

// natsTowerAPIPrefix is the path prefix of the nats-tower REST API.
const natsTowerAPIPrefix = "/api/nats-tower/"

// bearerTokenFromRequest extracts the bearer token from the Authorization
// header. The "Bearer" prefix is optional, mirroring PocketBase behavior.
func bearerTokenFromRequest(e *core.RequestEvent) string {
	token := e.Request.Header.Get("Authorization")
	if len(token) > 7 && strings.EqualFold(token[:7], "Bearer ") {
		return token[7:]
	}
	return token
}

// authenticateAPIToken validates the bearer token of the request against the
// nats_auth_api_tokens collection. It returns the matching token record on
// success. Invalid, expired or missing tokens yield an error that is either
// natsauth.ErrAPITokenNotFound or natsauth.ErrAPITokenExpired.
func authenticateAPIToken(e *core.RequestEvent) (*core.Record, error) {
	tokenValue := bearerTokenFromRequest(e)
	if tokenValue == "" {
		return nil, natsauth.ErrAPITokenNotFound
	}

	natsauthModule := utils.MustGetNATSAuth(e)
	return natsauthModule.AuthenticateAPIToken(e.Request.Context(), tokenValue)
}

func RegisterAPIRoutes(ctx context.Context,
	logger *slog.Logger,
	e *core.ServeEvent,
	metricsRegistry *prometheus.Registry,
	buildInfo *debug.BuildInfo,
	natsauthModule *natsauth.NATSAuthModule) error {

	metricsMiddleware := NewMetricMiddleware(metricsRegistry, nil)
	recordsMiddleware := metricsMiddleware.WrapHandler("/api/collections/:collection_id/records")
	recordMiddleware := metricsMiddleware.WrapHandler("/api/collections/:collection_id/records/:record_id")

	// Capture prometheus metrics
	e.Router.BindFunc(func(e *core.RequestEvent) error {
		// only capture /api/* routes, that are NOT /api/build_info && /api/nats-tower/*
		// So, basically Pocketbase API routes only
		if !strings.HasPrefix(e.Request.URL.Path, "/api/") &&
			e.Request.URL.Path != "/api/build_info" &&
			!strings.HasPrefix(e.Request.URL.Path, "/api/nats-tower/") {
			return e.Next()
		}

		if !strings.HasPrefix(e.Request.URL.Path, "/api/collections/") {
			return e.Next()
		}

		// detect if the request is for a specific record or record list
		if strings.HasSuffix(e.Request.URL.Path, "/records") {
			return recordsMiddleware(e)
		}

		return recordMiddleware(e)
	})
	e.Router.GET("/metrics",
		func(e *core.RequestEvent) error {
			promhttp.HandlerFor(
				metricsRegistry,
				promhttp.HandlerOpts{}).ServeHTTP(e.Response, e.Request)
			return nil
		})

	// BuildInfo route
	e.Router.GET("/api/build_info",
		func(e *core.RequestEvent) error {
			info := buildInfoAPI{
				GoVersion: buildInfo.GoVersion,
			}
			for _, setting := range buildInfo.Settings {
				info.Settings = append(info.Settings, struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				}{
					Key:   setting.Key,
					Value: setting.Value,
				})
			}
			return e.JSON(http.StatusOK, info)
		}).BindFunc(metricsMiddleware.WrapHandler("/api/build_info"))

	e.Router.BindFunc(func(e *core.RequestEvent) error {
		// global middleware to inject stores, connections, etc
		e.Set("natsauth", natsauthModule)
		return e.Next()
	})

	// Note: PocketBase v0.42+ binds a global middleware (pbRejectUnknownToken)
	// that rejects any request carrying an unknown/expired Authorization
	// header with a 401, even on public endpoints. That breaks two things
	// for us: (1) the frontend SDK always attaches its stored token, so a
	// token that became invalid on the server side (e.g. after a password
	// change) permanently locks the user out of the app; and (2) our
	// installation routes authenticate their own bearer tokens (API tokens
	// with the "nt_" prefix), which PocketBase does not know about.
	//
	// We therefore unbind PocketBase's middleware and bind an equivalent
	// one with the same priority (so it runs at the same place in the
	// chain, after the auth token has been loaded) that skips the
	// nats-tower API paths. PocketBase-native routes keep their protection.
	// Note: the replacement must use a different id, because Unbind marks
	// the old id as excluded on the router root and loadMux would then
	// also skip a replacement handler with the same id.
	e.Router.Unbind(apis.DefaultRejectUnknownTokenMiddlewareId)
	e.Router.Bind(&hook.Handler[*core.RequestEvent]{
		Id:       "natsTowerRejectUnknownToken",
		Priority: apis.DefaultRejectUnknownTokenMiddlewarePriority,
		Func: func(e *core.RequestEvent) error {
			if strings.HasPrefix(e.Request.URL.Path, natsTowerAPIPrefix) {
				return e.Next()
			}
			// there is a token with the request but no associated auth record,
			// meaning that most likely the token is unknown, invalid or expired
			// (e.g. the user changed their password)
			if e.Auth == nil && bearerTokenFromRequest(e) != "" {
				return e.UnauthorizedError("", errors.New("unknown authorization token"))
			}
			return e.Next()
		},
	})

	installationGroup := e.Router.Group("/api/nats-tower/installations/{installation_id}")
	installationGroup.BindFunc(func(e *core.RequestEvent) error {
		requestInfo, err := e.RequestInfo()
		if err != nil {
			return e.Error(http.StatusInternalServerError, "Failed to get request info: ", err)
		}
		record, err := e.App.FindRecordById("nats_auth_operators", e.Request.PathValue("installation_id"))
		if err != nil {
			return e.Error(http.StatusInternalServerError, "Failed to find installation: ", err)
		}

		ok, err := e.App.CanAccessRecord(record, requestInfo, record.Collection().ViewRule)
		if err != nil {
			return e.Error(http.StatusInternalServerError, "Failed to check access: ", err)
		}
		if !ok {
			// The request is not authorized by a PocketBase auth record.
			// Try to authorize it with an API token that is bound to an
			// account of this installation.
			if e.Auth == nil && bearerTokenFromRequest(e) != "" {
				tokenRecord, tokenErr := authenticateAPIToken(e)
				if tokenErr != nil {
					if errors.Is(tokenErr, natsauth.ErrAPITokenNotFound) || errors.Is(tokenErr, natsauth.ErrAPITokenExpired) {
						return e.Error(http.StatusUnauthorized, "Invalid or expired API token", nil)
					}
					return e.Error(http.StatusInternalServerError, "Failed to validate API token: ", tokenErr)
				}

				accountRecord, accErr := e.App.FindRecordById("nats_auth_accounts", tokenRecord.GetString("account"))
				if accErr != nil || accountRecord.GetString("operator") != e.Request.PathValue("installation_id") {
					return e.Error(http.StatusForbidden, "API token is not valid for this installation", nil)
				}

				// API tokens only grant access to the account scoped API,
				// not to installation level endpoints.
				if !strings.Contains(e.Request.URL.Path, "/accounts/") {
					return e.Error(http.StatusForbidden, "API tokens only grant access to account scoped routes", nil)
				}

				e.Set(apiTokenRequestKey, tokenRecord)
				return e.Next()
			}

			return e.Error(http.StatusForbidden, "You do not have access to this installation", nil)
		}
		return e.Next()
	})

	// Register the API routes
	installationGroup.GET("/cluster_info",
		func(e *core.RequestEvent) error {
			installationID := e.Request.PathValue("installation_id")
			clusterInfo, err := getClusterInfo(e, installationID)
			if err != nil {
				return e.Error(http.StatusInternalServerError, "Failed to get cluster info: ", err)
			}
			return e.JSON(http.StatusOK, clusterInfo)
		}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/cluster_info"))

	installationGroup.GET("/cluster_state",
		func(e *core.RequestEvent) error {
			installationID := e.Request.PathValue("installation_id")
			return GetClusterState(e, installationID)
		}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/cluster_state"))

	accountGroup := installationGroup.Group("/accounts/{account_id}")
	accountGroup.BindFunc(func(e *core.RequestEvent) error {
		requestInfo, err := e.RequestInfo()
		if err != nil {
			return e.Error(http.StatusInternalServerError, "Failed to get request info: ", err)
		}
		record, err := e.App.FindRecordById("nats_auth_accounts", e.Request.PathValue("account_id"))
		if err != nil {
			return e.Error(http.StatusInternalServerError, "Failed to find account: ", err)
		}

		ok, err := e.App.CanAccessRecord(record, requestInfo, record.Collection().ViewRule)
		if err != nil {
			return e.Error(http.StatusInternalServerError, "Failed to check access: ", err)
		}
		if !ok {
			// The request is not authorized by a PocketBase auth record.
			// It may have been authorized by an API token in the
			// installation group middleware; the token must then be
			// scoped to this account.
			if tokenRecord, isToken := e.Get(apiTokenRequestKey).(*core.Record); isToken {
				if tokenRecord.GetString("account") == e.Request.PathValue("account_id") {
					return e.Next()
				}
				return e.Error(http.StatusForbidden, "API token is not scoped to this account", nil)
			}

			return e.Error(http.StatusForbidden, "You do not have access to this account", nil)
		}
		return e.Next()
	})

	accountGroup.POST("/users/shortlived",
		func(e *core.RequestEvent) error {
			installationID := e.Request.PathValue("installation_id")
			accountID := e.Request.PathValue("account_id")
			return GenerateShortLivedUser(e, installationID, accountID)
		}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/accounts/:account_id/users/shortlived"))

	accountGroup.GET("/streams",
		func(e *core.RequestEvent) error {
			installationID := e.Request.PathValue("installation_id")
			accountID := e.Request.PathValue("account_id")
			return GetStreamList(e, installationID, accountID)
		}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/accounts/:account_id/streams"))

	{ // EXPORTS
		installationGroup.GET("/exports",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				return ListInstallationExports(e, installationID)
			}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/exports"))

		accountGroup.GET("/exports",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				accountID := e.Request.PathValue("account_id")
				return ListAccountExports(e, installationID, accountID)
			}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/accounts/:account_id/exports"))

		accountGroup.POST("/exports",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				accountID := e.Request.PathValue("account_id")
				return UpsertAccountExport(e, installationID, accountID)
			})

		accountGroup.GET("/exports/{export_name}",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				accountID := e.Request.PathValue("account_id")
				exportName := e.Request.PathValue("export_name")
				return DeleteAccountExport(e, installationID, accountID, exportName)
			}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/accounts/:account_id/exports/:export_name"))
	}

	{ // IMPORTS
		accountGroup.GET("/imports",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				accountID := e.Request.PathValue("account_id")
				return ListAccountImports(e, installationID, accountID)
			}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/accounts/:account_id/imports"))

		accountGroup.POST("/imports",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				accountID := e.Request.PathValue("account_id")
				return UpsertAccountImport(e, installationID, accountID)
			})

		accountGroup.DELETE("/imports/{import_name}",
			func(e *core.RequestEvent) error {
				installationID := e.Request.PathValue("installation_id")
				accountID := e.Request.PathValue("account_id")
				importName := e.Request.PathValue("import_name")
				return DeleteAccountImport(e, installationID, accountID, importName)
			}).BindFunc(metricsMiddleware.WrapHandler("/api/nats-tower/installations/:installation_id/accounts/:account_id/imports/:import_name"))
	}

	return nil
}

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Maswi01/mascoapartments/backend/internal/auth"
	"github.com/Maswi01/mascoapartments/backend/internal/buildings"
	"github.com/Maswi01/mascoapartments/backend/internal/sms"
	"github.com/go-sql-driver/mysql"
	"github.com/joho/godotenv"
)

func main() {
	_ = godotenv.Load()
	database, err := openDatabase()
	if err != nil {
		log.Fatal(err)
	}
	defer database.Close()

	authService, err := auth.NewService(database, os.Getenv("JWT_SECRET"), sessionIdleTimeout())
	if err != nil {
		log.Fatal(err)
	}
	service := buildings.NewMySQLService(database)
	handler := buildings.NewHandler(service)

	smsService, err := sms.NewService(database, sms.NewClient(os.Getenv("NEXTSMS_API_TOKEN"), os.Getenv("NEXTSMS_SENDER_ID"), os.Getenv("NEXTSMS_URL")), envInt("SMS_REMINDER_HOUR", 8))
	if err != nil {
		log.Fatal(err)
	}
	handler.OnPaymentCreated = smsService.PaymentReceived
	if smsService.Enabled() {
		go func() {
			for {
				smsService.RunReminders()
				time.Sleep(time.Hour)
			}
		}()
	} else {
		log.Print("SMS disabled: set NEXTSMS_URL, NEXTSMS_API_TOKEN and NEXTSMS_SENDER_ID to enable")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", healthHandler)
	mux.HandleFunc("POST /api/v1/auth/login", loginHandler(authService))
	mux.HandleFunc("GET /api/v1/auth/me", meHandler())
	mux.HandleFunc("POST /api/v1/auth/logout", logoutHandler(authService))
	mux.HandleFunc("PUT /api/v1/auth/me", updateProfileHandler(authService))
	mux.HandleFunc("POST /api/v1/auth/me/password", changePasswordHandler(authService))
	mux.Handle("GET /api/v1/auth/users", adminOnly(usersHandler(authService)))
	mux.Handle("POST /api/v1/auth/users", adminOnly(createUserHandler(authService)))
	mux.Handle("GET /api/v1/auth/roles", adminOnly(rolesHandler(authService)))
	mux.Handle("POST /api/v1/auth/roles", adminOnly(createRoleHandler(authService)))
	mux.Handle("GET /api/v1/auth/permissions", adminOnly(permissionsHandler(authService)))
	mux.Handle("GET /api/v1/auth/roles/{role}/permissions", adminOnly(rolePermissionsHandler(authService)))
	mux.Handle("POST /api/v1/auth/roles/{role}/permissions", adminOnly(grantRolePermissionHandler(authService)))
	mux.Handle("DELETE /api/v1/auth/roles/{role}/permissions/{permission}", adminOnly(revokeRolePermissionHandler(authService)))
	mux.Handle("PATCH /api/v1/auth/users/{id}/status", adminOnly(updateUserStatusHandler(authService)))
	mux.Handle("GET /api/v1/sms/logs", adminOnly(smsLogsHandler(smsService)))
	mux.Handle("GET /api/v1/sms/settings", adminOnly(smsSettingsHandler(smsService)))
	mux.Handle("PUT /api/v1/sms/settings", adminOnly(smsSaveSettingsHandler(smsService)))
	mux.Handle("GET /api/v1/sms/templates", adminOnly(smsTemplatesHandler(smsService)))
	mux.Handle("PUT /api/v1/sms/templates/{kind}", adminOnly(smsSaveTemplateHandler(smsService)))
	mux.Handle("POST /api/v1/sms/notices", adminOnly(smsNoticeHandler(smsService)))
	mux.Handle("POST /api/v1/auth/users/{id}/password", adminOnly(resetPasswordHandler(authService)))
	mux.Handle("POST /api/v1/auth/users/{id}/roles", adminOnly(assignRoleHandler(authService)))
	handler.RegisterRoutes(mux)

	server := &http.Server{
		Addr:    ":" + envOrDefault("API_PORT", "6400"),
		Handler: withCORS(requireAuth(authService, mux)),
	}

	log.Printf("API listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}

func loginHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var credentials struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(request.Body).Decode(&credentials); err != nil || credentials.Username == "" || credentials.Password == "" {
			writeAuthError(writer, http.StatusBadRequest, "username and password are required")
			return
		}
		token, user, err := authService.Login(credentials.Username, credentials.Password)
		if err != nil {
			writeAuthError(writer, http.StatusUnauthorized, "invalid username or password")
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"token": token, "user": user, "idle_minutes": int(sessionIdleTimeout().Minutes())})
	}
}

type contextKey string

const currentUserContextKey contextKey = "currentUser"

func requireAuth(authService *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api/v1/health" || request.URL.Path == "/api/v1/auth/login" || request.Method == http.MethodOptions {
			next.ServeHTTP(writer, request)
			return
		}
		value := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
		if value == "" || value == request.Header.Get("Authorization") {
			writeAuthError(writer, http.StatusUnauthorized, "authentication required")
			return
		}
		currentUser, err := authService.Authenticate(value)
		if err != nil {
			writeAuthError(writer, http.StatusUnauthorized, "session expired, please sign in again")
			return
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(request.Context(), currentUserContextKey, currentUser)))
	})
}

func adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		user, ok := currentUserFromRequest(request)
		if !ok {
			writeAuthError(writer, http.StatusUnauthorized, "authentication required")
			return
		}
		for _, role := range user.Roles {
			if role == "Administrator" {
				next.ServeHTTP(writer, request)
				return
			}
		}
		writeAuthError(writer, http.StatusForbidden, "administrator access required")
	})
}

func currentUserFromRequest(request *http.Request) (*auth.User, bool) {
	user, ok := request.Context().Value(currentUserContextKey).(*auth.User)
	return user, ok
}

func envInt(key string, fallback int) int {
	value, err := strconv.Atoi(os.Getenv(key))
	if err != nil {
		return fallback
	}
	return value
}

func smsLogsHandler(smsService *sms.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		logs, err := smsService.ListLogs(0)
		if err != nil {
			writeAuthError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"data": logs, "enabled": smsService.Enabled()})
	}
}

func smsSettingsHandler(smsService *sms.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(smsService.GetSettings())
	}
}

func smsSaveSettingsHandler(smsService *sms.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var settings sms.Settings
		if err := json.NewDecoder(request.Body).Decode(&settings); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid settings payload")
			return
		}
		if err := smsService.SaveSettings(settings); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func smsTemplatesHandler(smsService *sms.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"data": smsService.ListTemplates()})
	}
}

func smsSaveTemplateHandler(smsService *sms.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			Body string `json:"body"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid template payload")
			return
		}
		if err := smsService.SaveTemplate(request.PathValue("kind"), input.Body); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func smsNoticeHandler(smsService *sms.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			BuildingID uint64   `json:"building_id"`
			TenantIDs  []uint64 `json:"tenant_ids"`
			Message    string   `json:"message"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid notice payload")
			return
		}
		count, err := smsService.SendNotice(input.BuildingID, input.TenantIDs, input.Message)
		if err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusAccepted)
		json.NewEncoder(writer).Encode(map[string]int{"queued": count})
	}
}

func sessionIdleTimeout() time.Duration {
	minutes, err := strconv.Atoi(os.Getenv("SESSION_IDLE_MINUTES"))
	if err != nil || minutes <= 0 {
		minutes = 15
	}
	return time.Duration(minutes) * time.Minute
}

func logoutHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		user, ok := currentUserFromRequest(request)
		if !ok {
			writeAuthError(writer, http.StatusUnauthorized, "session expired, please sign in again")
			return
		}
		if err := authService.Logout(user.SessionID); err != nil {
			writeAuthError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func meHandler() http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		user, ok := currentUserFromRequest(request)
		if !ok {
			writeAuthError(writer, http.StatusUnauthorized, "session expired, please sign in again")
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(user)
	}
}

func updateProfileHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		user, ok := currentUserFromRequest(request)
		if !ok {
			writeAuthError(writer, http.StatusUnauthorized, "session expired, please sign in again")
			return
		}
		var payload struct {
			FullName string `json:"full_name"`
			Email    string `json:"email"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid profile payload")
			return
		}
		updated, err := authService.UpdateProfile(user.ID, payload.FullName, payload.Email)
		if err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(updated)
	}
}

func changePasswordHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		user, ok := currentUserFromRequest(request)
		if !ok {
			writeAuthError(writer, http.StatusUnauthorized, "session expired, please sign in again")
			return
		}
		var payload struct {
			CurrentPassword string `json:"current_password"`
			NewPassword     string `json:"new_password"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid password payload")
			return
		}
		if err := authService.ChangePassword(user.ID, payload.CurrentPassword, payload.NewPassword); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]string{"status": "password updated"})
	}
}

func usersHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		users, err := authService.ListUsers()
		if err != nil {
			writeAuthError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"data": users})
	}
}

func createUserHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var input auth.UserInput
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid user payload")
			return
		}
		user, err := authService.CreateUser(input)
		if err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusCreated)
		json.NewEncoder(writer).Encode(user)
	}
}

func rolesHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		roles, err := authService.ListRoles()
		if err != nil {
			writeAuthError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"data": roles})
	}
}

func createRoleHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid role payload")
			return
		}
		if err := authService.CreateRole(input.Name); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusCreated)
	}
}

func permissionsHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		permissions, err := authService.ListPermissions()
		if err != nil {
			writeAuthError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"data": permissions})
	}
}

func rolePermissionsHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		permissions, err := authService.ListRolePermissions(request.PathValue("role"))
		if err != nil {
			writeAuthError(writer, http.StatusInternalServerError, err.Error())
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(map[string]interface{}{"data": permissions})
	}
}

func grantRolePermissionHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			Permission string `json:"permission"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid permission payload")
			return
		}
		if err := authService.SetRolePermission(request.PathValue("role"), input.Permission, true); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func revokeRolePermissionHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if err := authService.SetRolePermission(request.PathValue("role"), request.PathValue("permission"), false); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func updateUserStatusHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		id, err := strconv.ParseUint(request.PathValue("id"), 10, 64)
		if err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid user id")
			return
		}
		var input struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid status payload")
			return
		}
		if err := authService.UpdateUserStatus(id, input.Status); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func resetPasswordHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		id, err := strconv.ParseUint(request.PathValue("id"), 10, 64)
		if err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid user id")
			return
		}
		var input struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid password payload")
			return
		}
		if err := authService.ResetPassword(id, input.Password); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func assignRoleHandler(authService *auth.Service) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		id, err := strconv.ParseUint(request.PathValue("id"), 10, 64)
		if err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid user id")
			return
		}
		var input struct {
			Role string `json:"role"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			writeAuthError(writer, http.StatusBadRequest, "invalid role payload")
			return
		}
		if err := authService.AssignRole(id, input.Role); err != nil {
			writeAuthError(writer, http.StatusBadRequest, err.Error())
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

func writeAuthError(writer http.ResponseWriter, code int, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(code)
	json.NewEncoder(writer).Encode(map[string]string{"error": message})
}

func openDatabase() (*sql.DB, error) {
	config := mysql.NewConfig()
	config.User = os.Getenv("DB_USER")
	config.Passwd = os.Getenv("DB_PASSWORD")
	config.Net = "tcp"
	config.Addr = envOrDefault("DB_HOST", "127.0.0.1") + ":" + envOrDefault("DB_PORT", "3306")
	config.DBName = os.Getenv("DB_NAME")
	config.ParseTime = true

	database, err := sql.Open("mysql", config.FormatDSN())
	if err != nil {
		return nil, err
	}
	if err := database.Ping(); err != nil {
		return nil, err
	}
	return database, nil
}

func envOrDefault(key string, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func healthHandler(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Content-Type", "application/json")
	json.NewEncoder(writer).Encode(map[string]string{"status": "ok"})
}

func withCORS(next http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, origin := range strings.Split(os.Getenv("FRONTEND_ORIGIN"), ",") {
		if origin = strings.TrimRight(strings.TrimSpace(origin), "/"); origin != "" {
			allowed[origin] = true
		}
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		origin := request.Header.Get("Origin")
		if origin != "" {
			if !allowed[origin] {
				writeAuthError(writer, http.StatusForbidden, "origin not allowed")
				return
			}
			writer.Header().Set("Access-Control-Allow-Origin", origin)
			writer.Header().Add("Vary", "Origin")
		}
		writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if request.Method == http.MethodOptions {
			writer.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(writer, request)
	})
}

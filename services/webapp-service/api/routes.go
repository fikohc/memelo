package api

import "github.com/labstack/echo/v4"

// RegisterRoutes serves the API. Every request reads its login from the
// session cookie; anyone may read, only a logged-in user may change memes
// (their own).
func RegisterRoutes(e *echo.Echo, h *Handlers, auth *AuthHandlers, sessions *Sessions) {
	anyone := []echo.MiddlewareFunc{sessions.Middleware}
	users := []echo.MiddlewareFunc{sessions.Middleware, RequireUser}

	e.POST("/api/auth/signup", auth.Signup, anyone...)
	e.POST("/api/auth/login", auth.Login, anyone...)
	e.POST("/api/auth/logout", auth.Logout, anyone...)
	e.GET("/api/auth/me", auth.Me, anyone...)

	e.GET("/api/memes", h.SearchMemes, anyone...)
	e.GET("/api/memes/:id", h.GetMeme, anyone...)
	e.GET("/api/tags", h.ListTags, anyone...)
	e.GET("/api/health", h.Health)

	e.POST("/api/memes/get-upload-url", h.GetUploadUrl, users...)
	e.POST("/api/memes/parse-by-token", h.ParseByToken, users...)
	e.PATCH("/api/memes/:id", h.UpdateMeme, users...)
	e.DELETE("/api/memes/:id", h.DeleteMeme, users...)
	e.POST("/api/memes/:id/recompute", h.RecomputeMeme, users...)
	e.POST("/api/memes/:id/update-media/:field", h.UpdateMemeMedia, users...)
	e.GET("/api/jobs/:id", h.GetJob, users...)
}

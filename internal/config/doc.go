// Package config loads the single .env file into a typed, validated Config.
//
// Responsibility: read .env (via godotenv), coerce every value to its type, apply
// defaults, and validate. On any problem it returns one Config-kind error that
// lists every bad or missing value at once, so an operator fixes them in one pass
// (README "every problem is listed at once").
//
// Why one file, no globals: all site-specific values live in .env so the same
// .exe works for any site (ground rule 7). Nothing here reads the environment
// implicitly; the path is passed in.
//
// Must never: log secrets. The Config holds the token and password, but only the
// Redacted view is ever printed. See 02-Build-Guide.md ground rule 6.
package config

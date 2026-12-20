package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/DIMO-Network/identity-api/graph"
	"github.com/DIMO-Network/identity-api/internal/config"
	"github.com/DIMO-Network/identity-api/internal/loader"
	"github.com/DIMO-Network/identity-api/internal/repositories/base"
	"github.com/DIMO-Network/identity-api/internal/services"
	"github.com/DIMO-Network/server-garage/pkg/fibercommon"
	"github.com/DIMO-Network/server-garage/pkg/mcpserver"
	"github.com/DIMO-Network/shared/pkg/db"
	"github.com/DIMO-Network/shared/pkg/kafka"
	"github.com/DIMO-Network/shared/pkg/settings"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/adaptor"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"
	"github.com/vektah/gqlparser/v2/ast"
)

func main() {
	ctx := context.Background()
	logger := zerolog.New(os.Stdout).With().Timestamp().Str("app", "identity-api").Logger()

	settings, err := settings.LoadConfig[config.Settings]("settings.yaml")
	if err != nil {
		logger.Fatal().Err(err).Msg("Couldn't load settings.")
	}

	zl, err := zerolog.ParseLevel(settings.LogLevel)
	if err != nil {
		logger.Fatal().Err(err).Msgf("Error parsing log level from %q.", settings.LogLevel)
	}

	logger = logger.Level(zl)

	logger.Info().Msgf("Loaded configuration. Addresses: Registry %s, Vehicle %s, Aftermarket Device %s.", settings.DIMORegistryAddr, settings.VehicleNFTAddr, settings.AftermarketDeviceAddr)

	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		command := "up"
		if len(os.Args) > 2 {
			command = os.Args[2]
			if command == "down-to" || command == "up-to" {
				command = command + " " + os.Args[3]
			}
		}
		migrateDatabase(logger, &settings, command)
		return
	}

	catalogSettings, err := settings.DefinitionsCatalog()
	if err != nil {
		logger.Fatal().Err(err).Msg("Invalid device definitions catalog settings.")
	}
	maxStaleness := "disabled"
	if catalogSettings.MaxStaleness > 0 {
		maxStaleness = catalogSettings.MaxStaleness.String()
	}
	logger.Info().Str("url", catalogSettings.URL).Int("minCount", catalogSettings.MinCount).
		Str("maxStaleness", maxStaleness).Msg("Device definitions catalog configured.")

	dbs := db.NewDbConnectionFromSettings(context.Background(), &settings.DB, true)
	dbs.WaitForDB(logger)

	startContractEventsConsumer(ctx, &logger, &settings, dbs)

	repoLogger := logger.With().Str("component", "repository").Logger()
	baseRepo := base.NewRepository(dbs, settings, &repoLogger)

	resolver, err := graph.NewResolver(baseRepo)
	if err != nil {
		logger.Fatal().Err(err).Msg("Couldn't create the GraphQL resolver.")
	}
	// Before the server starts listening, so a pod warms its catalog rather
	// than loading it on the first query that needs it.
	resolver.StartBackground()

	cfg := graph.Config{Resolvers: resolver}

	serveMonitoring(strconv.Itoa(settings.MonPort), &logger)

	es := graph.NewExecutableSchema(cfg)
	complexityLimit := graph.ComplexityLimit{Max: settings.MaxQueryComplexity}
	s := newDefaultServer(es, complexityLimit)

	// The GraphQL error presenter logs through zerolog.Ctx, so the request
	// context carries the logger on both entry points.
	srv := withLogger(&logger, loader.Middleware(dbs, s, settings, &repoLogger))

	mcpHandler, err := mcpserver.New(graph.NewMCPExecutor(es, complexityLimit), "DIMO Identity", "0.1.0", "identity",
		mcpserver.WithTools(graph.MCPTools),
		mcpserver.WithCondensedSchema(graph.CondensedSchema),
	)
	if err != nil {
		logger.Fatal().Err(err).Msg("Failed to create MCP handler")
	}

	// Wrap the MCP handler so that zerolog.Ctx inside mcpserver picks up our logger.
	mcpWithLogger := withLogger(&logger, mcpHandler)

	// Dataloaders are attached per-request; MCP resolvers need them just like GraphQL.
	mcpWithLoaders := loader.Middleware(dbs, mcpWithLogger, settings, &repoLogger)

	http.Handle("/", playground.Handler("GraphQL playground", "/query"))
	http.Handle("/query", graph.LimitBodyBytes(srv))
	http.Handle("/mcp", graph.LimitBodyBytes(mcpWithLoaders))

	logger.Info().Msgf("Server started on port: %d", settings.Port)

	logger.Fatal().Err(http.ListenAndServe(fmt.Sprintf(":%d", settings.Port), nil)).Msg("Server shut down.")
}

func startContractEventsConsumer(ctx context.Context, logger *zerolog.Logger, settings *config.Settings, dbs db.Store) {
	kc := kafka.Config{
		Brokers: strings.Split(settings.KafkaBrokers, ","),
		Topic:   settings.ContractsEventTopic,
		Group:   "identity-api",
	}

	cevConsumer := services.NewContractsEventsConsumer(dbs, logger, settings)

	if err := kafka.Consume(ctx, kc, cevConsumer.Process, logger); err != nil {
		logger.Fatal().Err(err).Msg("Couldn't start event consumer.")
	}

	logger.Info().Msg("Contract events consumer started.")
}

func serveMonitoring(port string, logger *zerolog.Logger) *fiber.App {
	logger.Info().Str("port", port).Msg("Starting monitoring web server.")

	monApp := fiber.New(fiber.Config{DisableStartupMessage: true})
	monApp.Use(fibercommon.DecompressionLimit(0))

	monApp.Get("/", func(c *fiber.Ctx) error { return nil })
	monApp.Get("/metrics", adaptor.HTTPHandler(promhttp.Handler()))

	go func() {
		if err := monApp.Listen(":" + port); err != nil {
			logger.Fatal().Err(err).Str("port", port).Msg("Failed to start monitoring web server.")
		}
	}()

	return monApp
}

func newDefaultServer(es graphql.ExecutableSchema, exts ...graphql.HandlerExtension) *handler.Server {
	srv := handler.New(es)

	// The schema has no subscriptions and no Upload scalar, so there is no
	// WebSocket or multipart transport.
	srv.AddTransport(transport.Options{})
	srv.AddTransport(transport.GET{})
	srv.AddTransport(transport.POST{})

	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))

	srv.Use(extension.Introspection{})
	for _, ext := range exts {
		srv.Use(ext)
	}
	srv.Use(extension.AutomaticPersistedQuery{
		Cache: lru.New[string](100),
	})

	// Raw resolver errors reach clients as a coded "internal server error"
	// and are logged whole; the MCP executor gets the same policy.
	graph.ApplyErrorPolicy(srv)
	graph.ApplyQueryLimits(srv)

	return srv
}

// withLogger puts logger on each request's context for zerolog.Ctx.
func withLogger(logger *zerolog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(logger.WithContext(r.Context())))
	})
}

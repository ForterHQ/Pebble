package main

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/mail"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	"github.com/spf13/cobra"

	"pebble/server/auth"
	"pebble/server/storage/tursodb"
	"pebble/server/sync/platform"
	"pebble/server/sync/server"
)

func main() {
	var httpAddr string
	run := func(_ *cobra.Command, _ []string) {
		serve(httpAddr)
	}
	root := &cobra.Command{
		Use:               "pebble",
		Short:             "Pebble server",
		Args:              cobra.NoArgs,
		Run:               run,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the Pebble HTTP server",
		Args:  cobra.NoArgs,
		Run:   run,
	}
	serveCmd.Flags().StringVar(&httpAddr, "http", "", "HTTP listen address (defaults to PEBBLE_HTTP_ADDR or 127.0.0.1:8090)")
	root.AddCommand(serveCmd)
	models := &cobra.Command{Use: "models", Short: "管理 SDK 模型"}
	var language, schemaPath, output string
	generate := &cobra.Command{Use: "generate", Short: "从管理后台导出的同步 Schema 生成模型", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(schemaPath)
			if err != nil {
				return err
			}
			source, err := syncserver.GenerateModels(raw, language)
			if err != nil {
				return err
			}
			if output != "" {
				return os.WriteFile(output, []byte(source), 0644)
			}
			_, err = cmd.OutOrStdout().Write([]byte(source))
			return err
		}}
	generate.Flags().StringVar(&language, "language", "swift", "swift 或 rust")
	generate.Flags().StringVar(&schemaPath, "schema", "pebble.schema.json", "同步 Schema 文件路径")
	generate.Flags().StringVarP(&output, "output", "o", "", "输出文件，默认写入标准输出")
	models.AddCommand(generate)
	root.AddCommand(models)
	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

func serve(publicAddr string) {
	dataDir := os.Getenv("PEBBLE_DATA_DIR")
	if dataDir == "" {
		dataDir = "./_db"
	}
	if publicAddr == "" {
		publicAddr = os.Getenv("PEBBLE_HTTP_ADDR")
	}
	if publicAddr == "" {
		publicAddr = "127.0.0.1:8090"
	}
	publicListener, err := net.Listen("tcp", publicAddr)
	if err != nil {
		log.Fatal(err)
	}
	listeners := make([]net.Listener, 3)
	for i := range listeners {
		listeners[i], err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Fatal(err)
		}
	}

	admin := pebble.NewWithConfig(pebble.Config{DefaultDataDir: filepath.Join(dataDir, "system"), DBConnect: tursodb.Connect})
	dev := pebble.NewWithConfig(pebble.Config{DefaultDataDir: filepath.Join(dataDir, "development"), DBConnect: tursodb.Connect})
	prod := pebble.NewWithConfig(pebble.Config{DefaultDataDir: filepath.Join(dataDir, "production"), DBConnect: tursodb.Connect})
	for _, setup := range []struct {
		app  *pebble.Pebble
		mode string
	}{{dev, "development"}, {prod, "production"}} {
		config, err := syncserver.ReadConfig(setup.mode)
		if err != nil {
			log.Fatal(err)
		}
		if err := platform.Install(setup.app, platform.Options{Mode: setup.mode, SyncConfig: config, CloudProduction: prod}); err != nil {
			log.Fatal(err)
		}
	}
	for _, app := range []*pebble.Pebble{admin, dev, prod} {
		if err := app.Bootstrap(); err != nil {
			log.Fatal(err)
		}
	}
	if err := platform.InstallEnvironmentSchemaDeployment(dev, prod); err != nil {
		log.Fatal(err)
	}
	installSharedAdminEndpoints(admin)

	admin.OnServe().BindFunc(func(e *core.ServeEvent) error { e.Listener = listeners[0]; e.InstallerFunc = nil; return e.Next() })
	dev.OnServe().BindFunc(func(e *core.ServeEvent) error { e.Listener = listeners[1]; e.InstallerFunc = nil; return e.Next() })
	prod.OnServe().BindFunc(func(e *core.ServeEvent) error { e.Listener = listeners[2]; e.InstallerFunc = nil; return e.Next() })
	for _, app := range []*pebble.Pebble{admin, dev, prod} {
		go serveEnvironment(app)
	}

	adminURL, _ := url.Parse("http://" + listeners[0].Addr().String())
	devURL, _ := url.Parse("http://" + listeners[1].Addr().String())
	prodURL, _ := url.Parse("http://" + listeners[2].Addr().String())
	adminProxy := environmentProxy(adminURL)
	devProxy := environmentProxy(devURL)
	prodProxy := environmentProxy(prodURL)
	gateway := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isSharedAdminPath(r.URL.Path, admin) {
			adminProxy.ServeHTTP(w, r)
			return
		}
		environment := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Sync-Environment")))
		// Browser callbacks from Apple cannot set the SDK environment header.
		switch r.URL.Path {
		case auth.AppleBrowserCallbackPath("development"):
			environment = "development"
		case auth.AppleBrowserCallbackPath("production"):
			environment = "production"
		}

		if environment == "" {
			environment = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("syncEnvironment")))
		}
		var target *pebble.Pebble
		var proxy *httputil.ReverseProxy
		switch environment {
		case "", "development", "dev":
			target, proxy = dev, devProxy
		case "production", "prod":
			target, proxy = prod, prodProxy
		default:
			http.Error(w, "未知环境", http.StatusBadRequest)
			return
		}
		if target == dev && r.URL.Path == "/api/sql" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Development 环境禁止执行原始 SQL，请通过集合管理和 Schema 部署操作变更结构。"})
			return
		}
		// Superuser identities are canonical in the system database. For each
		// environment request, mirror the authenticated identity and exchange the
		// shared token for a target-environment token. App-user tokens pass through.
		rawToken := bearerToken(r.Header.Get("Authorization"))
		tokenInQuery := false
		if rawToken == "" {
			rawToken = r.URL.Query().Get("token")
			tokenInQuery = rawToken != ""
		}
		if rawToken != "" {
			if shared, err := admin.FindAuthRecordByToken(rawToken, core.TokenTypeAuth); err == nil && shared.IsSuperuser() {
				local, err := mirrorSuperuser(target, shared)
				if err != nil {
					http.Error(w, "管理员身份同步失败", http.StatusInternalServerError)
					return
				}
				localToken, err := local.NewAuthToken()
				if err != nil {
					http.Error(w, "管理员会话生成失败", http.StatusInternalServerError)
					return
				}
				if tokenInQuery {
					query := r.URL.Query()
					query.Set("token", localToken)
					r.URL.RawQuery = query.Encode()
				} else {
					r.Header.Set("Authorization", localToken)
				}
			}
		}
		proxy.ServeHTTP(w, r)
	})
	publicServer := &http.Server{Handler: gateway, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := publicServer.Serve(publicListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("public gateway stopped: %v", err)
		}
	}()
	log.Printf("Pebble 已启动：%s (Development / Production)", publicAddr)
	log.Printf("管理员账号在系统公共数据中管理；若尚无管理员，访问后台可创建首位超级管理员")

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	<-signals
	_ = publicServer.Close()
	for _, app := range []*pebble.Pebble{admin, dev, prod} {
		terminate(app)
	}
}

func isSharedAdminPath(path string, admin core.App) bool {
	if path == "/api/sync/v1/system/status" || path == "/api/sync/v1/system/first-admin" || strings.HasPrefix(path, "/api/sync/v1/system/public-tables") {
		return true
	}
	const prefix = "/api/collections/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	rest := strings.TrimPrefix(path, prefix)
	collectionKey := strings.SplitN(rest, "/", 2)[0]
	if collectionKey == "_superusers" {
		return true
	}
	collection, err := admin.FindCollectionByNameOrId("_superusers")
	return err == nil && collectionKey == collection.Id
}

func bearerToken(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(value), "bearer ") {
		return strings.TrimSpace(value[7:])
	}
	return value
}

func mirrorSuperuser(targetApp core.App, source *core.Record) (*core.Record, error) {
	targetCollection, err := targetApp.FindCollectionByNameOrId("_superusers")
	if err != nil {
		return nil, err
	}
	local, err := targetApp.FindRecordById(targetCollection, source.Id)
	if err != nil {
		local = core.NewRecord(targetCollection)
		local.Id = source.Id
		// Environment shadows can mint environment-local tokens but never accept
		// the shared admin password or its password hash.
		local.SetRandomPassword()
	}
	for _, field := range source.Collection().Fields {
		if field.GetName() == "password" || field.GetName() == "tokenKey" {
			continue
		}
		local.SetRaw(field.GetName(), source.GetRaw(field.GetName()))
	}
	if err := targetApp.Save(local); err != nil {
		return nil, err
	}
	return local, nil
}

func installSharedAdminEndpoints(app *pebble.Pebble) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		sharedTables := e.Router.Group("/api/sync/v1/system/public-tables").Bind(apis.RequireSuperuserAuth())
		sharedTables.GET("", func(re *core.RequestEvent) error {
			rows := []struct {
				Name string `db:"name" json:"name"`
			}{}
			if err := re.App.DB().NewQuery(`SELECT name FROM sqlite_master WHERE type='table' AND name GLOB '_*' AND name NOT LIKE 'sqlite_%' ORDER BY name`).All(&rows); err != nil {
				return re.InternalServerError("读取系统公共表失败", err)
			}
			return re.JSON(http.StatusOK, rows)
		})
		sharedTables.GET("/{name}", func(re *core.RequestEvent) error {
			name := re.Request.PathValue("name")
			var exists int
			if err := re.App.DB().NewQuery(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name={:name} AND name NOT LIKE 'sqlite_%'`).Bind(dbx.Params{"name": name}).Row(&exists); err != nil {
				return re.InternalServerError("读取系统公共表失败", err)
			}
			if exists == 0 {
				return re.NotFoundError("系统公共表不存在", nil)
			}
			page, _ := strconv.Atoi(re.Request.URL.Query().Get("page"))
			if page < 1 {
				page = 1
			}
			if page > 10000 {
				page = 10000
			}
			quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
			rows, err := re.App.DB().NewQuery(`SELECT * FROM ` + quoted + ` LIMIT 100 OFFSET ` + strconv.Itoa((page-1)*100)).Rows()
			if err != nil {
				return re.InternalServerError("读取系统公共表失败", err)
			}
			defer rows.Close()
			columns, err := rows.Columns()
			if err != nil {
				return re.InternalServerError("读取系统公共表失败", err)
			}
			result := []map[string]any{}
			for rows.Next() {
				values := make([]any, len(columns))
				pointers := make([]any, len(columns))
				for i := range values {
					pointers[i] = &values[i]
				}
				if err := rows.Scan(pointers...); err != nil {
					return re.InternalServerError("读取系统公共表失败", err)
				}
				item := map[string]any{}
				for i, column := range columns {
					lower := strings.ToLower(column)
					if strings.Contains(lower, "password") || strings.Contains(lower, "secret") || strings.Contains(lower, "token") || strings.Contains(lower, "credential") || strings.Contains(lower, "signing_key") || strings.Contains(lower, "private_key") || strings.Contains(lower, "code_hash") || lower == "config" || lower == "value" {
						item[column] = "[已隐藏]"
					} else {
						item[column] = values[i]
					}
				}
				result = append(result, item)
			}
			if err := rows.Err(); err != nil {
				return re.InternalServerError("读取系统公共表失败", err)
			}
			return re.JSON(http.StatusOK, map[string]any{"name": name, "page": page, "page_size": 100, "columns": columns, "rows": result})
		})
		e.Router.GET("/api/sync/v1/system/status", func(re *core.RequestEvent) error {
			count, err := re.App.CountRecords("_superusers")
			if err != nil {
				return re.InternalServerError("读取管理员状态失败", err)
			}
			return re.JSON(http.StatusOK, map[string]bool{"admin_initialized": count > 0})
		})
		e.Router.POST("/api/sync/v1/system/first-admin", func(re *core.RequestEvent) error {
			var input struct {
				Email           string `json:"email"`
				Password        string `json:"password"`
				PasswordConfirm string `json:"passwordConfirm"`
			}
			if err := json.NewDecoder(re.Request.Body).Decode(&input); err != nil {
				return re.BadRequestError("请求内容无效，请刷新页面后重试", nil)
			}
			input.Email = strings.TrimSpace(input.Email)
			parsedEmail, err := mail.ParseAddress(input.Email)
			if err != nil || parsedEmail.Address != input.Email {
				return re.BadRequestError("邮箱格式不正确，请输入有效的邮箱地址", nil)
			}
			if len([]rune(input.Password)) < 10 {
				return re.BadRequestError("密码至少需要 10 个字符", nil)
			}
			if input.Password != input.PasswordConfirm {
				return re.BadRequestError("两次输入的密码不一致", nil)
			}
			var created *core.Record
			err = re.App.RunInTransaction(func(tx core.App) error {
				count, err := tx.CountRecords("_superusers")
				if err != nil {
					return err
				}
				if count != 0 {
					return errors.New("首位超级管理员已创建")
				}
				if _, err := tx.FindAuthRecordByEmail("_superusers", input.Email); err == nil {
					return errors.New("该邮箱已被其他超级管理员使用")
				}
				collection, err := tx.FindCollectionByNameOrId("_superusers")
				if err != nil {
					return err
				}
				created = core.NewRecord(collection)
				created.SetEmail(input.Email)
				created.SetPassword(input.Password)
				created.Set("passwordConfirm", input.PasswordConfirm)
				return tx.Save(created)
			})
			if err != nil {
				message := err.Error()
				switch message {
				case "首位超级管理员已创建":
					return re.BadRequestError("超级管理员已创建，请返回登录页面", nil)
				case "该邮箱已被其他超级管理员使用":
					return re.BadRequestError("该邮箱已被使用，请更换邮箱", nil)
				default:
					log.Printf("创建首位超级管理员失败: %v", err)
					return re.BadRequestError("管理员信息未通过校验，请检查邮箱和密码后重试", nil)
				}
			}
			return re.JSON(http.StatusCreated, map[string]bool{"created": true})
		})
		return e.Next()
	})
}

func environmentProxy(target *url.URL) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(request *http.Request) { publicHost := request.Host; director(request); request.Host = publicHost }
	return proxy
}
func serveEnvironment(app *pebble.Pebble) {
	if err := apis.Serve(app, apis.ServeConfig{ShowStartBanner: false}); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("Pebble environment server stopped: %v", err)
	}
}
func terminate(app *pebble.Pebble) {
	event := &core.TerminateEvent{App: app}
	_ = app.OnTerminate().Trigger(event, func(e *core.TerminateEvent) error { return nil })
}

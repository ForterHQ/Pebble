package cloudmethods

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
)

//go:embed runtime.js
var runtimeSource string

const (
	workerArgument = "--pebble-cloud-worker"
	workerTimeout  = 3 * time.Second
	maxWire        = 512 << 10
	workerMemory   = 128 << 20
	maxLogs        = 30
)

var workerSlots = make(chan struct{}, 4)
var syntaxPosition = regexp.MustCompile(`(?m)\.js:(?: Line )?(\d+):(\d+)`)
var promiseType = reflect.TypeFor[*goja.Promise]()

type workerRequest struct {
	Source      string          `json:"source"`
	Name        string          `json:"name"`
	Input       json.RawMessage `json:"input"`
	UserID      string          `json:"userId"`
	Environment string          `json:"environment"`
	Event       *eventContext   `json:"event,omitempty"`
	Validate    bool            `json:"validate"`
}

type workerMessage struct {
	Kind       string          `json:"kind"`
	Data       json.RawMessage `json:"data,omitempty"`
	Error      *clientError    `json:"error,omitempty"`
	Diagnostic string          `json:"diagnostic,omitempty"`
	Location   *sourceLocation `json:"location,omitempty"`
}

type sourceLocation struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type Execution struct {
	Result     json.RawMessage   `json:"result"`
	Logs       []json.RawMessage `json:"logs"`
	Diagnostic string            `json:"diagnostic,omitempty"`
	Writes     int               `json:"writes"`
	ElapsedMS  int64             `json:"elapsedMs"`
	Committed  bool              `json:"committed"`
	WriteState string            `json:"writeState"`
	Location   *sourceLocation   `json:"location,omitempty"`
	Database   *databaseFailure  `json:"database,omitempty"`
}

// Workers enter before the application or its test harness opens databases.
func init() {
	if len(os.Args) == 2 && os.Args[1] == workerArgument {
		os.Exit(workerMain(os.Stdin, os.Stdout))
	}
}

func wireScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 16<<10), maxWire)
	return scanner
}

func workerMain(in io.Reader, out io.Writer) int {
	debug.SetMemoryLimit(workerMemory / 2)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		sample := time.NewTicker(20 * time.Millisecond)
		defer sample.Stop()
		for {
			select {
			case <-stop:
				return
			case <-sample.C:
				var stats runtime.MemStats
				runtime.ReadMemStats(&stats)
				if stats.HeapAlloc+stats.StackInuse > workerMemory {
					os.Exit(2)
				}
			}
		}
	}()
	scanner := wireScanner(in)
	if !scanner.Scan() {
		return 1
	}
	request, err := decodeValue[workerRequest](scanner.Bytes())
	if err != nil {
		return 1
	}
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	vm := goja.New()
	vm.SetMaxCallStackSize(256)

	message := func() workerMessage {
		fail := func(err error) workerMessage {
			return workerMessage{Kind: "error", Diagnostic: limitString(err.Error(), 4096), Location: errorLocation(err, request.Name+".js")}
		}
		factory, err := vm.RunScript("pebble-runtime.js", runtimeSource)
		if err != nil {
			return fail(err)
		}
		makeContext, ok := goja.AssertFunction(factory)
		if !ok {
			return fail(errors.New("云方法运行时初始化失败"))
		}
		user, _ := json.Marshal(map[string]string{"id": request.UserID, "environment": request.Environment})
		bridge := func(query string) string {
			if len(query) > maxResult || !json.Valid([]byte(query)) {
				panic(vm.NewTypeError("数据库操作超出输入上限"))
			}
			if err := encoder.Encode(workerMessage{Kind: "query", Data: json.RawMessage(query)}); err != nil {
				panic(vm.NewTypeError("数据库连接已结束"))
			}
			if !scanner.Scan() {
				panic(vm.NewTypeError("数据库连接已结束"))
			}
			reply, err := decodeValue[workerMessage](scanner.Bytes())
			if err != nil || reply.Kind != "response" {
				panic(vm.NewTypeError("数据库连接已结束"))
			}
			return string(reply.Data)
		}
		logs := 0
		log := func(data string) {
			if logs >= maxLogs {
				return
			}
			logs++
			if len(data) > 4096 {
				data = `["日志超过 4 KiB"]`
			}
			_ = encoder.Encode(workerMessage{Kind: "log", Data: json.RawMessage(data)})
		}
		event, _ := json.Marshal(request.Event)
		globals, err := makeContext(goja.Undefined(), vm.ToValue(bridge), vm.ToValue(log), vm.ToValue(string(user)), vm.ToValue(string(event)))
		if err != nil {
			return fail(err)
		}
		runtimeObject := globals.ToObject(vm)
		program, err := goja.Compile(request.Name+".js", request.Source, true)
		if err != nil {
			return fail(err)
		}
		if _, err := vm.RunProgram(program); err != nil {
			return fail(err)
		}
		handle, ok := goja.AssertFunction(vm.Get("handle"))
		if !ok {
			return fail(errors.New("请在脚本中定义 function handle(input, ctx)"))
		}
		if request.Validate {
			return workerMessage{Kind: "result", Data: json.RawMessage("null")}
		}

		parse, _ := goja.AssertFunction(runtimeObject.Get("parse"))
		input, err := parse(goja.Undefined(), vm.ToValue(string(request.Input)))
		if err != nil {
			return fail(err)
		}
		result, err := handle(goja.Undefined(), input, runtimeObject.Get("ctx"))
		if err != nil {
			message := fail(err)
			var exception *goja.Exception
			if errors.As(err, &exception) {
				readError, _ := goja.AssertFunction(runtimeObject.Get("error"))
				value, readErr := readError(goja.Undefined(), exception.Value())
				if readErr == nil {
					message.Error, _ = decodeValue[*clientError]([]byte(value.String()))
				}
			}
			return message
		}
		if object, ok := result.(*goja.Object); ok && object.ExportType() == promiseType {
			return fail(errors.New("handle 必须同步返回 JSON"))
		}
		finish, _ := goja.AssertFunction(runtimeObject.Get("finish"))
		value, err := finish(goja.Undefined(), result)
		if err != nil {
			return fail(err)
		}
		raw := value.String()
		if len(raw) > maxResult || !json.Valid([]byte(raw)) {
			return fail(errors.New("返回值必须是有效 JSON，最多 128 KiB"))
		}
		return workerMessage{Kind: "result", Data: json.RawMessage(raw)}
	}()
	if err := encoder.Encode(message); err != nil {
		return 1
	}
	return 0
}

func errorLocation(err error, source string) *sourceLocation {
	var exception *goja.Exception
	if errors.As(err, &exception) {
		for _, frame := range exception.Stack() {
			if frame.SrcName() == source {
				pos := frame.Position()
				return &sourceLocation{Line: pos.Line, Column: pos.Column}
			}
		}
	}
	if match := syntaxPosition.FindStringSubmatch(err.Error()); match != nil {
		line, _ := strconv.Atoi(match[1])
		column, _ := strconv.Atoi(match[2])
		return &sourceLocation{Line: line, Column: column}
	}
	return nil
}

func limitString(s string, limit int) string {
	if len(s) > limit {
		for limit > 0 && !utf8.RuneStart(s[limit]) {
			limit--
		}
		return s[:limit]
	}
	return s
}

func runWorker(ctx context.Context, request workerRequest, output *Execution, query func(json.RawMessage) (any, error)) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, binary, workerArgument)
	command.Env = []string{"GOMAXPROCS=1"}
	command.Dir = string(os.PathSeparator)
	command.Stderr = io.Discard
	stdin, err := command.StdinPipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	defer stdout.Close()
	if err := command.Start(); err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()

	encoder := json.NewEncoder(stdin)
	encoder.SetEscapeHTML(false)
	scanner := wireScanner(stdout)
	if err := encoder.Encode(request); err != nil {
		return err
	}
	for scanner.Scan() {
		message, err := decodeValue[workerMessage](scanner.Bytes())
		if err != nil {
			return err
		}
		switch message.Kind {
		case "log":
			if len(output.Logs) < maxLogs {
				output.Logs = append(output.Logs, message.Data)
			}
		case "query":
			if query == nil {
				return errors.New("云方法校验期间不能访问数据库")
			}
			result, err := query(message.Data)
			if err != nil {
				var failure *databaseFailure
				if errors.As(err, &failure) {
					output.Database = failure
				}
				return err
			}
			payload, err := json.Marshal(result)
			if err != nil {
				return err
			}
			if len(payload) > maxResult {
				return tooLarge()
			}
			if err := encoder.Encode(workerMessage{Kind: "response", Data: payload}); err != nil {
				return err
			}
		case "result", "error":
			waitErr := command.Wait()
			finished = true
			if waitErr != nil {
				return waitErr
			}
			output.Diagnostic = message.Diagnostic
			output.Location = message.Location
			if message.Kind == "result" && json.Valid(message.Data) {
				output.Result = message.Data
				return nil
			}
			if message.Error != nil && errorCode.MatchString(message.Error.Code) && len(message.Error.Message) <= 512 {
				message.Error.Status = 422
				return message.Error
			}
			return reject(422, "SCRIPT_FAILED", "JavaScript 执行失败")
		default:
			return errors.New("云方法执行器返回无效消息")
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New("云方法执行器异常退出")
}

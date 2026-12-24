#include <napi/native_api.h>
#include <cstddef>
#include <cstdint>
#include <memory>

extern "C" {
struct PebbleReply {
    int32_t status;
    uint8_t *data;
    size_t length;
    void *handle;
};
using PebbleCallback = void (*)(uintptr_t, PebbleReply);
void pebble_call(int32_t, void *, const uint8_t *, size_t, uintptr_t, PebbleCallback);
void pebble_close_handle(void *);
void pebble_release_handle(void *);
void pebble_release_data(uint8_t *, size_t);
}

namespace {

constexpr const char *Codes[] = {
    "", "INVALID_ARGUMENT", "DATABASE", "CANCELLED", "CLOSED",
    "ACCOUNT_MISMATCH", "UNSUPPORTED_FORMAT", "PEBBLE_SERVICE",
};

struct Promise {
    napi_deferred deferred;
};

void FreeHandle(napi_env, void *handle, void *)
{
    pebble_close_handle(handle);
    pebble_release_handle(handle);
}

struct PendingReply {
    PebbleReply value;

    ~PendingReply()
    {
        pebble_release_data(value.data, value.length);
        pebble_release_handle(value.handle);
    }
};

void FreeBuffer(napi_env, void *data, void *length)
{
    pebble_release_data(static_cast<uint8_t *>(data), reinterpret_cast<uintptr_t>(length));
}

void FreePromise(napi_env, void *data, void *)
{
    delete static_cast<Promise *>(data);
}

void Reject(napi_env env, napi_deferred deferred, const char *code, const char *message, size_t length)
{
    napi_value text;
    napi_value category;
    napi_value error;
    if (napi_create_string_utf8(env, message, length, &text) == napi_ok &&
        napi_create_string_utf8(env, code, NAPI_AUTO_LENGTH, &category) == napi_ok &&
        napi_create_error(env, category, text, &error) == napi_ok) {
        napi_reject_deferred(env, deferred, error);
    }
}

void Deliver(napi_env env, napi_value, void *context, void *data)
{
    std::unique_ptr<PendingReply> reply(static_cast<PendingReply *>(data));
    if (!env || !reply) {
        return;
    }
    auto deferred = static_cast<Promise *>(context)->deferred;
    auto &result = reply->value;
    if (result.status) {
        auto code = static_cast<size_t>(result.status);
        Reject(env, deferred, code < sizeof(Codes) / sizeof(*Codes) ? Codes[code] : "DATABASE",
            reinterpret_cast<const char *>(result.data), result.length);
        return;
    }
    napi_value value;
    napi_status status;
    if (result.handle) {
        status = napi_create_external(env, result.handle, FreeHandle, nullptr, &value);
        if (status == napi_ok) {
            result.handle = nullptr;
        }
    } else if (result.length) {
        status = napi_create_external_arraybuffer(env, result.data, result.length, FreeBuffer,
            reinterpret_cast<void *>(result.length), &value);
        if (status == napi_ok) {
            result.data = nullptr;
        } else {
            void *buffer;
            status = napi_create_arraybuffer(env, result.length, &buffer, &value);
            if (status == napi_ok) {
                __builtin_memcpy(buffer, result.data, result.length);
            }
        }
    } else {
        status = napi_get_null(env, &value);
    }
    if (status == napi_ok) {
        napi_resolve_deferred(env, deferred, value);
    } else {
        Reject(env, deferred, "DATABASE", "Could not deliver database result", NAPI_AUTO_LENGTH);
    }
}

void Complete(uintptr_t context, PebbleReply result)
{
    auto callback = reinterpret_cast<napi_threadsafe_function>(context);
    auto reply = std::make_unique<PendingReply>();
    reply->value = result;
    if (napi_call_threadsafe_function(callback, reply.get(), napi_tsfn_nonblocking) == napi_ok) {
        reply.release();
    }
    napi_release_threadsafe_function(callback, napi_tsfn_release);
}

napi_value Call(napi_env env, napi_callback_info info)
{
    napi_value args[3];
    size_t count = 3;
    int32_t operation;
    void *handle = nullptr;
    napi_typedarray_type type;
    void *input = nullptr;
    size_t length = 0;

    if (napi_get_cb_info(env, info, &count, args, nullptr, nullptr) != napi_ok || count != 3 ||
        napi_get_value_int32(env, args[0], &operation) != napi_ok || operation < 0 || operation > 49 ||
        (operation != 0 && operation != 6 && napi_get_value_external(env, args[1], &handle) != napi_ok) ||
        napi_get_typedarray_info(env, args[2], &type, &length, &input, nullptr, nullptr) != napi_ok ||
        type != napi_uint8_array) {
        napi_throw_type_error(env, "INVALID_ARGUMENT", "Invalid Pebble native arguments");
        return nullptr;
    }

    auto request = std::make_unique<Promise>();
    napi_value promise;
    if (napi_create_promise(env, &request->deferred, &promise) != napi_ok) {
        napi_throw_error(env, "DATABASE", "Could not allocate Pebble promise");
        return nullptr;
    }

    napi_value name;
    napi_threadsafe_function callback;
    if (napi_create_string_utf8(env, "Pebble database", NAPI_AUTO_LENGTH, &name) != napi_ok ||
        napi_create_threadsafe_function(env, nullptr, nullptr, name, 1, 1, request.get(),
            FreePromise, request.get(), Deliver, &callback) != napi_ok) {
        Reject(env, request->deferred, "DATABASE", "Could not allocate Pebble callback", NAPI_AUTO_LENGTH);
        return promise;
    }
    request.release();
    pebble_call(operation, handle, static_cast<const uint8_t *>(input), length,
        reinterpret_cast<uintptr_t>(callback), Complete);
    return promise;
}

napi_value Close(napi_env env, napi_callback_info info)
{
    napi_value arg;
    size_t count = 1;
    void *handle = nullptr;
    if (napi_get_cb_info(env, info, &count, &arg, nullptr, nullptr) != napi_ok || count != 1 ||
        napi_get_value_external(env, arg, &handle) != napi_ok) {
        napi_throw_type_error(env, "INVALID_ARGUMENT", "A Pebble handle is required");
        return nullptr;
    }
    pebble_close_handle(handle);
    napi_value result;
    napi_get_undefined(env, &result);
    return result;
}

napi_value Init(napi_env env, napi_value exports)
{
    const napi_property_descriptor callbacks[] = {
        {"call", nullptr, Call, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"close", nullptr, Close, nullptr, nullptr, nullptr, napi_default, nullptr},
    };
    if (napi_define_properties(env, exports, sizeof(callbacks) / sizeof(*callbacks), callbacks) != napi_ok) {
        return nullptr;
    }
    return exports;
}

napi_module module = {1, 0, nullptr, Init, "pebble_rust", nullptr, {0}};
}

extern "C" __attribute__((constructor)) void RegisterPebbleRust()
{
    napi_module_register(&module);
}

// Package main is the narrow C ABI used by the Pebble Swift package.
package main

/*
#include <stdlib.h>
#include <stdint.h>
typedef void (*PebbleSyncWake)(void *, int);
static inline void pebble_sync_wake(PebbleSyncWake wake, void *context, int dataChanged) { wake(context, dataChanged); }
*/
import "C"

import (
	"bytes"
	"encoding/json"
	"strconv"
	"sync"
	"sync/atomic"
	"unsafe"

	"pebble/server/sync/client/mobile"
	local "pebble/server/sync/client/sync"
	"pebble/server/sync/protocol"
)

type mobileState struct {
	client             *mobile.Client
	mu                 sync.Mutex
	updates            int64
	dataChanges        int64
	credentialWarnings int64
	uploadError        syncError
	downloadError      syncError
	applied            json.RawMessage
	uploading          bool
	wake               C.PebbleSyncWake
	wakeContext        unsafe.Pointer
}

type syncError struct {
	Status    int    `json:"status"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func (s *mobileState) OnDataChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dataChanges++
	s.wakeLocked(1)
}

func (s *mobileState) OnApplied(value []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downloadError = syncError{}
	s.applied = value
	s.updates++
	s.wakeLocked(0)
}
func (s *mobileState) OnSyncError(direction mobile.SyncDirection, status int, message string, retryable bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := syncError{status, message, retryable}
	current := &s.downloadError
	if direction == mobile.Upload {
		current = &s.uploadError
	}
	if *current != value {
		*current = value
		s.wakeLocked(0)
	}
}

func (s *mobileState) OnCredentialsExpiring() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credentialWarnings++
	s.wakeLocked(0)
}

func (s *mobileState) OnStatusChanged() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wakeLocked(0)
}

func (s *mobileState) OnUploadChanged(uploading bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uploading = uploading
	s.wakeLocked(0)
}

func (s *mobileState) wakeLocked(dataChanged C.int) {
	// The callback only signals Swift. Keeping it under the lock makes
	// unregistering wait for any callback using the old context.
	if s.wake != nil {
		C.pebble_sync_wake(s.wake, s.wakeContext, dataChanged)
	}
}

var clients sync.Map
var counter atomic.Uint64

func client(id C.uint64_t) *mobileState {
	value, _ := clients.Load(uint64(id))
	return value.(*mobileState)
}

func errorString(err error) *C.char {
	if err == nil {
		return nil
	}
	return C.CString(err.Error())
}

func jsonResult(value []byte, err error) *C.char {
	type result struct {
		Value json.RawMessage `json:"value,omitempty"`
		Error string          `json:"error,omitempty"`
	}
	var response result
	if err != nil {
		response.Error = err.Error()
	} else {
		response.Value = value
	}
	raw, _ := json.Marshal(response)
	return C.CString(string(raw))
}

//export PebbleSyncOpen
func PebbleSyncOpen(path, identity, base, environment *C.char, id *C.uint64_t) *C.char {
	db, err := mobile.Open(C.GoString(path), C.GoString(identity), C.GoString(base), C.GoString(environment))
	if err != nil {
		return errorString(err)
	}
	key := counter.Add(1)
	clients.Store(key, &mobileState{client: db})
	*id = C.uint64_t(key)
	return nil
}

//export PebbleSyncClose
func PebbleSyncClose(id C.uint64_t) {
	if value, ok := clients.LoadAndDelete(uint64(id)); ok {
		_ = value.(*mobileState).client.Close()
	}
}

//export PebbleSyncSetWake
func PebbleSyncSetWake(id C.uint64_t, wake C.PebbleSyncWake, context unsafe.Pointer) {
	state := client(id)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.wake, state.wakeContext = wake, context
}

//export PebbleSyncStop
func PebbleSyncStop(id C.uint64_t) {
	state := client(id)
	state.client.Stop()
	state.mu.Lock()
	defer state.mu.Unlock()
	state.uploadError, state.downloadError = syncError{}, syncError{}
	state.applied = nil
	state.wakeLocked(0)
}

//export PebbleSyncCredentials
func PebbleSyncCredentials(id C.uint64_t, token, keyID, key *C.char) *C.char {
	state := client(id)
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := state.client.SetCredentials(C.GoString(token), C.GoString(keyID), C.GoString(key)); err != nil {
		return errorString(err)
	}
	if state.uploadError.Status == 401 {
		state.uploadError = syncError{}
	}
	if state.downloadError.Status == 401 {
		state.downloadError = syncError{}
	}
	return nil
}

//export PebbleSyncStart
func PebbleSyncStart(id C.uint64_t, streams *C.char) *C.char {
	state := client(id)
	data := []byte(C.GoString(streams))
	var options struct {
		UpdateSubscriptions  bool    `json:"update_subscriptions"`
		ActiveSubscriptions  []int64 `json:"active_subscriptions"`
		ConnectionGeneration uint64  `json:"connection_generation"`
	}
	if err := json.Unmarshal(data, &options); err != nil {
		return errorString(err)
	}
	if options.UpdateSubscriptions && state.client.UpdateActiveSubscriptions(options.ActiveSubscriptions) {
		return nil
	}
	state.client.Stop()
	state.mu.Lock()
	state.applied = nil
	state.uploadError, state.downloadError = syncError{}, syncError{}
	state.mu.Unlock()
	return errorString(state.client.Start(data, state, options.ConnectionGeneration))
}

//export PebbleSyncSubscribe
func PebbleSyncSubscribe(id C.uint64_t, payload *C.char) *C.char {
	subscription, err := client(id).client.Subscribe([]byte(C.GoString(payload)))
	data, _ := json.Marshal(subscription)
	return jsonResult(data, err)
}

//export PebbleSyncUnsubscribe
func PebbleSyncUnsubscribe(id C.uint64_t, subscription C.int64_t) *C.char {
	return errorString(client(id).client.Unsubscribe(int64(subscription)))
}

//export PebbleSyncReplaceSchema
func PebbleSyncReplaceSchema(id C.uint64_t, payload *C.char) *C.char {
	return errorString(client(id).client.ReplaceSchema([]byte(C.GoString(payload))))
}

//export PebbleSyncReplaceRawTables
func PebbleSyncReplaceRawTables(id C.uint64_t, payload *C.char) *C.char {
	return errorString(client(id).client.ReplaceRawTables([]byte(C.GoString(payload))))
}

//export PebbleSyncCreateRawTableCRUDTriggers
func PebbleSyncCreateRawTableCRUDTriggers(id C.uint64_t, table *C.char) *C.char {
	return errorString(client(id).client.CreateRawTableCRUDTriggers(C.GoString(table)))
}

//export PebbleSyncNotifyLocalWrite
func PebbleSyncNotifyLocalWrite(id C.uint64_t) {
	client(id).client.NotifyLocalWrite()
}

//export PebbleSyncDiffJSON
func PebbleSyncDiffJSON(before, after *C.char) *C.char {
	diff, err := local.DiffJSON(C.GoString(before), C.GoString(after))
	data, _ := json.Marshal(diff)
	return jsonResult(data, err)
}

//export PebbleSyncRows
func PebbleSyncRows(id C.uint64_t, table, bucket *C.char) *C.char {
	return jsonResult(client(id).client.RowsInBucket(C.GoString(table), C.GoString(bucket)))
}

//export PebbleSyncStreamRows
func PebbleSyncStreamRows(id C.uint64_t, table, index *C.char) *C.char {
	value, err := strconv.ParseInt(C.GoString(index), 10, 64)
	if err != nil {
		return jsonResult(nil, err)
	}
	return jsonResult(client(id).client.StreamRows(C.GoString(table), value))
}

//export PebbleSyncStatus
func PebbleSyncStatus(id C.uint64_t) *C.char {
	state := client(id)
	state.mu.Lock()
	uploadError, downloadError := state.uploadError, state.downloadError
	uploading := state.uploading
	updates, applied, dataChanges := state.updates, state.applied, state.dataChanges
	credentialWarnings := state.credentialWarnings
	state.mu.Unlock()
	value, err := state.client.Status()
	if err != nil {
		return jsonResult(nil, err)
	}
	raw, err := json.Marshal(map[string]any{
		"store": json.RawMessage(value), "updates": updates, "applied": applied, "data_changes": dataChanges,
		"credential_warnings": credentialWarnings, "uploading": uploading, "upload_error": uploadError, "download_error": downloadError,
	})
	return jsonResult(raw, err)
}

//export PebbleSyncFailures
func PebbleSyncFailures(id C.uint64_t) *C.char {
	return jsonResult(client(id).client.Failures())
}

//export PebbleSyncValidateUpload
func PebbleSyncValidateUpload(data *C.char) *C.char {
	var upload syncproto.Upload
	if err := json.Unmarshal([]byte(C.GoString(data)), &upload); err != nil {
		return errorString(err)
	}
	for i := range upload.Entries {
		if bytes.Equal(upload.Entries[i].Old, []byte("null")) {
			upload.Entries[i].Old = nil
		}
	}
	return errorString(upload.ValidateSize())
}

//export PebbleSyncClear
func PebbleSyncClear(id C.uint64_t, clearLocal, soft, discardPending C.int) *C.char {
	return errorString(client(id).client.Clear(clearLocal != 0, soft != 0, discardPending != 0))
}

//export PebbleSyncTriggerResync
func PebbleSyncTriggerResync(id C.uint64_t, clearProgress, redownload C.int) *C.char {
	return errorString(client(id).client.TriggerResync(clearProgress != 0, redownload != 0))
}

//export PebbleSyncRequestCheckpoint
func PebbleSyncRequestCheckpoint(id C.uint64_t, generation C.uint64_t) *C.char {
	return jsonResult(client(id).client.RequestCheckpoint(uint64(generation)))
}

//export PebbleSyncNewID
func PebbleSyncNewID() *C.char {
	id, err := mobile.NewID()
	raw, _ := json.Marshal(id)
	return jsonResult(raw, err)
}

func main() {}

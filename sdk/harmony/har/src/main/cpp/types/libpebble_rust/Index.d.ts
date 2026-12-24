interface PebbleNative {
  call(operation: number, handle: object | null, payload: Uint8Array): Promise<object | ArrayBuffer | null>;
  close(handle: object): void;
}

declare const native: PebbleNative;
export default native;

#!/usr/bin/env python3
"""Start an isolated dual-environment dashboard for manual review."""
import os
import pathlib
import socket
import subprocess
import tempfile

root = pathlib.Path(__file__).resolve().parent.parent
with tempfile.TemporaryDirectory(prefix='sync-auth-review-') as directory:
    binary = str(pathlib.Path(directory) / 'pebble')
    env = dict(os.environ, PEBBLE_DATA_DIR=directory, GOCACHE='/private/tmp/sync-go-cache')
    subprocess.run(['go', 'build', '-tags', 'no_default_driver', '-o', binary, './server/cmd/pebble'], cwd=root, env=env, check=True)
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        port = sock.getsockname()[1]
    base = 'http://127.0.0.1:' + str(port)
    env.update(PEBBLE_HTTP_ADDR='127.0.0.1:' + str(port), PEBBLE_PUBLIC_URL=base)
    print('Review dashboard: ' + base + '/_/', flush=True)
    print('Open the dashboard to create the shared first superuser. Module settings remain environment-specific.', flush=True)
    server = subprocess.Popen([binary], cwd=root, env=env)
    try:
        server.wait()
    except KeyboardInterrupt:
        pass
    finally:
        server.terminate()
        try:
            server.wait(timeout=10)
        except subprocess.TimeoutExpired:
            server.kill()
            server.wait()

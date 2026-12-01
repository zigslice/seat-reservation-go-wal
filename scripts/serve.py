#!/usr/bin/env python3
"""Start the standalone local Caddy/Go server without an external repository."""
import argparse
import json
import os
from pathlib import Path
import socket

ROOT = Path(__file__).resolve().parent.parent

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--seats', type=int, default=2700)
    parser.add_argument('--port', type=int, default=19202)
    parser.add_argument('--wal', default='run/manual-2700.wal')
    args = parser.parse_args()
    if not 1 <= args.seats <= 99999999 or not 1 <= args.port <= 65535:
        parser.error('seats must be 1..99999999 and port 1..65535')
    with socket.socket() as sock:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        sock.bind(('127.0.0.1', args.port))
    wal = (ROOT / args.wal).resolve()
    wal.parent.mkdir(parents=True, exist_ok=True)
    (ROOT/'run').mkdir(exist_ok=True)
    config = {'admin': {'disabled': True, 'config': {'persist': False}},
              'apps': {'layer4': {'servers': {'local': {
                  'listen': [f'127.0.0.1:{args.port}'],
                  'routes': [{'handle': [{'handler': 'seatbench', 'seats': args.seats,
                                         'wal': str(wal), 'buffer_size': 65536}]}]
              }}}}}
    path = ROOT/'run'/f'server-{args.port}.json'
    path.write_text(json.dumps(config, indent=2))
    env = dict(os.environ, XDG_DATA_HOME=str(ROOT/'run/caddy-data'),
               XDG_CONFIG_HOME=str(ROOT/'run/caddy-config'))
    env.pop('SEAT_PROFILE_DIR', None)
    print(f'UI: http://127.0.0.1:{args.port}/status', flush=True)
    print(f'Journal: {wal} (existing state is recovered)', flush=True)
    os.chdir(ROOT)
    os.execve(str(ROOT/'bin/caddy-seat'), ['caddy-seat', 'run', '--config', str(path)], env)

if __name__ == '__main__':
    main()

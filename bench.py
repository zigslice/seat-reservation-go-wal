#!/usr/bin/env python3
"""Isolated local benchmark. Never resets an existing journal or stops other apps."""
import argparse
import hashlib
from datetime import datetime
import platform
import re
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import time
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parent

def hardware_info():
    """Record useful platform facts without publishing the machine hostname."""
    info = {'system': platform.system(), 'release': platform.release(),
            'architecture': platform.machine(), 'logical_cpus': os.cpu_count()}
    try:
        info['memory_bytes'] = os.sysconf('SC_PAGE_SIZE') * os.sysconf('SC_PHYS_PAGES')
    except (ValueError, OSError):
        pass
    if platform.system() == 'Darwin':
        info['cpu'] = subprocess.check_output(['sysctl', '-n', 'machdep.cpu.brand_string'], text=True).strip()
    elif platform.system() == 'Linux':
        cpuinfo = Path('/proc/cpuinfo')
        if cpuinfo.exists():
            for line in cpuinfo.read_text().splitlines():
                if line.lower().startswith(('model name', 'hardware')) and ':' in line:
                    info['cpu'] = line.split(':', 1)[1].strip()
                    break
    return info


def wait_ready(url, process):
    for _ in range(600):
        if process.poll() is not None:
            raise RuntimeError('service exited; inspect service.log')
        try:
            with urllib.request.urlopen(url + '/api/v1/metrics', timeout=1) as response:
                return json.load(response)
        except OSError:
            time.sleep(.1)
    raise RuntimeError('service readiness timeout')

def main():
    p = argparse.ArgumentParser()
    p.add_argument('--latency', action='store_true', help='record per-request and admitted-user percentiles')
    p.add_argument('--http-buffer', type=int, default=0, help='native server HTTP buffers; pipeline default 65536')
    p.add_argument('--profile', action='store_true', help='collect CPU, contention and allocation profiles; diagnostic run only')
    p.add_argument('--binary-dir', default='bin', help='relative or absolute directory containing load and caddy-seat')
    p.add_argument('--engine', choices=['auto','goroutines','lanes','pipeline'], default='auto')
    p.add_argument('--layout', choices=['integrated', 'l4', 'native'], default='native')
    p.add_argument('--users', type=int, default=30000)
    p.add_argument('--mode', choices=['strict', 'sample'], default='strict')
    p.add_argument('--concurrency', type=int, default=None)
    p.add_argument('--connections', type=int, default=256)
    p.add_argument('--sample-size', type=int, default=4)
    p.add_argument('--port', type=int, default=19202)
    p.add_argument('--timeout', default='10m')
    p.add_argument('--label', default='')
    p.add_argument('--procs', type=int, default=4, help='GOMAXPROCS for server and client')
    a = p.parse_args()
    binaries = (ROOT/a.binary_dir).resolve()
    if a.concurrency is None:
        a.concurrency=16384 if a.mode=='sample' else 256
    if a.engine == 'auto':
        a.engine = 'pipeline' if a.mode == 'sample' else 'goroutines'
    if a.engine=='pipeline' and a.http_buffer==0:
        a.http_buffer=65536
    if a.latency and a.engine=='lanes':
        p.error('--latency requires the goroutines or pipeline engine')
    if a.mode=='strict' and a.engine!='goroutines':
        p.error('strict mode requires the goroutines engine')
    if a.engine=='pipeline' and a.concurrency>64*min(a.connections,a.concurrency):
        p.error('pipeline supports at most 64 active users per connection; increase --connections')
    if a.profile and a.layout!='native':
        p.error('dual-process profiling currently requires --layout native')
    if not re.fullmatch(r'[A-Za-z0-9._-]*', a.label):
        p.error('label may contain only letters, digits, dots, underscores and hyphens')
    for name in ['load', 'caddy-seat']:
        if not os.access(binaries/name, os.X_OK):
            p.error(f'missing executable {name}; run make build first')
    if a.users < 2 or a.concurrency < 1 or a.connections<1 or not 1<=a.sample_size<=65536:
        p.error('users >= 2 and concurrency >= 1 required')
    with socket.socket() as sock:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        sock.bind(('127.0.0.1', a.port))
    tag = datetime.now().strftime('%Y%m%d-%H%M%S-%f') + '-' + a.mode + '-' + str(a.users)
    if a.label:
        tag += '-' + a.label
    run = ROOT / 'results' / tag
    run.mkdir(parents=True, exist_ok=False)
    wal = ROOT / 'run' / (tag + '.wal')
    wal.parent.mkdir(exist_ok=True)
    if wal.exists():
        raise RuntimeError('refusing to reuse journal')
    cfg = {'admin': {'disabled': True, 'config': {'persist': False}},
           'apps': {'http': {'servers': {'bench': {
               'listen': ['127.0.0.1:' + str(a.port)], 'automatic_https': {'disable': True},
               'routes': [{'handle': [{'handler': 'seatbench', 'seats': a.users * 9 // 10,
                                      'wal': str(wal)}]}]}}}}}
    socket_dir = None
    backend_command = None
    if a.layout == 'native':
        cfg['apps'] = {'layer4': {'servers': {'bench': {
            'listen': ['127.0.0.1:' + str(a.port)],
            'routes': [{'handle': [{'handler':'seatbench','seats':a.users * 9 // 10,'wal':str(wal),'buffer_size':a.http_buffer}]}]
        }}}}
    if a.layout == 'l4':
        socket_dir = tempfile.TemporaryDirectory(prefix='seatbench-')
        backend_socket = Path(socket_dir.name) / 'backend.sock'
        backend_command = [str(ROOT/'bin/fast-server'), '--network', 'unix', '--listen', str(backend_socket),
                           '--seats', str(a.users * 9 // 10), '--wal', str(wal)]
        cfg['apps'] = {'layer4': {'servers': {'bench': {
            'listen': ['127.0.0.1:' + str(a.port)],
            'routes': [{'handle': [{'handler': 'proxy', 'upstreams': [{'dial': ['unix/' + str(backend_socket)]}]}]}]
        }}}}
        (run/'backend-command.json').write_text(json.dumps(backend_command, indent=2))
    (run / 'caddy.json').write_text(json.dumps(cfg, indent=2))
    env = dict(os.environ, GOMAXPROCS=str(a.procs), XDG_DATA_HOME=str(ROOT / 'run' / 'caddy-data'),
               XDG_CONFIG_HOME=str(ROOT / 'run' / 'caddy-config'))
    if a.profile:
        env['SEAT_PROFILE_DIR'] = str(run/'profiles')
    else:
        env.pop('SEAT_PROFILE_DIR',None)
    fingerprints = {}
    for path in sorted(ROOT.rglob('*.go')):
        if 'run' not in path.parts and 'bin' not in path.parts:
            fingerprints[str(path.relative_to(ROOT))]=hashlib.sha256(path.read_bytes()).hexdigest()
    for name in ['load','caddy-seat']:
        fingerprints['binary:'+name]=hashlib.sha256((binaries/name).read_bytes()).hexdigest()
    (run/'fingerprints.json').write_text(json.dumps(fingerprints,indent=2))
    (run / 'environment.json').write_text(json.dumps({
        'arguments': vars(a), 'hardware': hardware_info(),
        'caddy_version': subprocess.check_output([str(binaries/'caddy-seat'), 'version'], text=True),
        'profiles_enabled': a.profile,
        'go_version': subprocess.check_output(['go', 'version'], text=True),
        'load_binary': subprocess.check_output(['go', 'version', str(binaries/'load')], text=True),
        'server_binary': subprocess.check_output(['go', 'version', str(binaries/'caddy-seat')], text=True),
        'backend_binary': subprocess.check_output(['go', 'version', str(ROOT/'bin/fast-server')], text=True) if a.layout=='l4' else None,
    }, indent=2))
    url = 'http://127.0.0.1:' + str(a.port)
    processes = []
    try:
        with (run / 'service.log').open('w') as log:
            def start_backend():
                process = subprocess.Popen(backend_command, cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT)
                processes.append(process)
                for _ in range(600):
                    if process.poll() is not None:
                        raise RuntimeError('backend exited; inspect service.log')
                    if backend_socket.exists():
                        return process
                    time.sleep(.1)
                raise RuntimeError('backend readiness timeout')
            backend = start_backend() if backend_command else None
            server = subprocess.Popen([str(binaries/'caddy-seat'), 'run', '--config', str(run/'caddy.json')],
                                      cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT)
            processes.append(server)
            wait_ready(url, server)
            command = [str(binaries/'load'), '--base-url', url, '--users', str(a.users),
                       '--mode', a.mode, '--engine', a.engine, '--concurrency', str(a.concurrency), '--connections', str(a.connections),
                       '--sample-size', str(a.sample_size), '--delay', '100ms', '--max-time', a.timeout,
                       '--output', str(run/'result.json')]
            if a.latency:
                command += ['--latency']
            (run / 'command.json').write_text(json.dumps(command, indent=2))
            with (run / 'client.log').open('w') as client_log, (run / 'resources.csv').open('w') as resources:
                client = subprocess.Popen(command, cwd=ROOT, env=env, stdout=client_log, stderr=subprocess.STDOUT)
                processes.append(client)
                resources.write('elapsed_s,pid,cpu_percent,rss_kib\n')
                start = time.monotonic()
                while client.poll() is None:
                    for process in ([backend] if backend else []) + [server, client]:
                        rows = subprocess.check_output(['ps', '-p', str(process.pid), '-o', 'pid=,pcpu=,rss='], text=True).strip().split()
                        if len(rows) == 3:
                            resources.write(f'{time.monotonic()-start:.3f},' + ','.join(rows) + '\n')
                    resources.flush()
                    time.sleep(1)
                code = client.wait()
            result = json.loads((run/'result.json').read_text())
            result['deployment'] = a.layout
            (run/'result.json').write_text(json.dumps(result, indent=2) + '\n')
            display = dict(result)
            if 'latencies' in display:
                display['latencies'] = {name: {k: v for k, v in values.items() if k != 'buckets_upper_ns_count'} for name, values in result['latencies'].items()}
            print(json.dumps(display, indent=2), flush=True)
            # Force journal synchronization, then restart and independently audit replay.
            server.send_signal(signal.SIGTERM)
            server.wait(timeout=30)
            if backend:
                backend.send_signal(signal.SIGTERM)
                backend.wait(timeout=30)
                backend = start_backend()
            recovered = subprocess.Popen([str(binaries/'caddy-seat'), 'run', '--config', str(run/'caddy.json')],
                                         cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT)
            processes.append(recovered)
            wait_ready(url, recovered)
            with urllib.request.urlopen(url + '/api/v1/audit', timeout=30) as response:
                replay = json.load(response)
            (run/'replay-audit.json').write_text(json.dumps(replay, indent=2))
            if replay != result['server_audit']:
                raise RuntimeError('journal replay audit mismatch')
            print('RESULT_DIR=' + str(run), flush=True)
            return code
    finally:
        for process in reversed(processes):
            if process.poll() is None:
                process.send_signal(signal.SIGTERM)
                try:
                    process.wait(timeout=30)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
        if socket_dir:
            socket_dir.cleanup()

if __name__ == '__main__':
    raise SystemExit(main())

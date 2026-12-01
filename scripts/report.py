#!/usr/bin/env python3
"""Render a fresh result or a checked-in reference JSON as compact Markdown."""
import argparse
import json
from pathlib import Path

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('result', type=Path)
    args = parser.parse_args()
    data = json.loads(args.result.read_text())
    seconds = data['simulation_seconds']
    requests = sum(data[key] for key in ['status_requests', 'list_requests', 'lock_requests'])
    print(f"Users: {data['users']:,}; seats: {data['seats']:,}; successes: {data['success']:,}")
    print(f"Elapsed: {seconds:.3f}s; HTTP QPS: {requests/seconds:,.2f}; successful reservations/s: {data['success']/seconds:,.2f}")
    print(f"Mode: {data['mode']}; engine: {data.get('engine', 'legacy')}; active users: {data['concurrency']}; connections: {data.get('connections', 'legacy')}")
    print(f"Response bodies: {data['response_bytes']/1e6:,.3f} MB; minimum list-to-selection wait: {data['minimum_observed_wait_ms']:.6f} ms")
    print(f"Errors: {data['errors']}; duplicates: {data['duplicates']}; valid: {data['valid']}")
    if 'latencies' in data:
        print('\n| Metric | Samples | p95 ms | p99 ms |\n| --- | ---: | ---: | ---: |')
        for name in ['http_all', 'status', 'list', 'lock_all', 'successful_user']:
            h = data['latencies'][name]
            print(f"| {name} | {h['count']:,} | {h['p95_ms']:.3f} | {h['p99_ms']:.3f} |")
        print('\nHTTP latency includes connection waiting, full response reads and pipeline buffering when enabled; user latency includes think time and retries, excluding unadmitted backlog.')

if __name__ == '__main__':
    main()

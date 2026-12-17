#!/usr/bin/env python3
"""Forced-command deployment entry point. Accept only a revision and image ID."""
import datetime
import fcntl
import gzip
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import sqlite3
import subprocess
import sys
import time
import urllib.error
import urllib.request

ROOT = Path('/opt/aistudio2api')
SITE = Path('/etc/nginx/conf.d/aistudio2api-https.conf')
MAINTENANCE = ROOT / 'deploy-maintenance.conf'


def run(*args):
    return subprocess.run(args, check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE).stdout.decode()


def envfile(path):
    result = {}
    if path.exists():
        for line in path.read_text().splitlines():
            if line and not line.startswith('#') and '=' in line:
                key, value = line.split('=', 1)
                result[key] = value.strip().strip('"').strip("'")
    return result


def write(path, text):
    tmp = path.with_suffix(path.suffix + '.tmp')
    with open(tmp, 'w') as stream:
        os.chmod(tmp, 0o600)
        stream.write(text)
        stream.flush()
        os.fsync(stream.fileno())
    tmp.replace(path)


def main():
    args = shlex.split(os.environ.get('SSH_ORIGINAL_COMMAND', ''))
    if len(args) != 3 or args[0] != 'deploy' or not re.fullmatch('[0-9a-f]{40}', args[1]) or not re.fullmatch('sha256:[0-9a-f]{64}', args[2]):
        raise RuntimeError('Expected deploy REVISION IMAGE_ID')
    revision, archive_digest = args[1:]
    os.umask(0o077)
    lock = open(ROOT / '.deploy.lock', 'a')
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    release = ROOT / 'releases' / revision
    release.mkdir(parents=True, exist_ok=True)
    image = 'ghcr.io/ccfwwm/aistudio2api:sha-' + revision
    archive = release / 'image.tar'
    with gzip.GzipFile(fileobj=sys.stdin.buffer) as source, open(archive, 'wb') as dest:
        shutil.copyfileobj(source, dest)
    with open(archive, 'rb') as source:
        if 'sha256:' + hashlib.file_digest(source, 'sha256').hexdigest() != archive_digest:
            raise RuntimeError('Transferred image archive checksum mismatch')
    run('docker', 'load', '-i', str(archive))
    digest = run('docker', 'image', 'inspect', image, '--format', '{{.Id}}').strip()
    metadata = json.loads(run('docker', 'image', 'inspect', image))[0]
    if metadata['Config']['Labels'].get('org.opencontainers.image.revision') != revision:
        raise RuntimeError('Loaded image revision label mismatch')
    archive.unlink()
    compose = ROOT / 'docker-compose.yml'
    old_compose = compose.read_text()
    settings = ROOT / 'data/.env'
    old_env = settings.read_text()
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%SZ')
    backup = ROOT / 'backups' / stamp
    backup.mkdir(parents=True, exist_ok=False)
    for src in [compose, settings, SITE]:
        shutil.copy2(src, backup / src.name)
    cfg = envfile(settings)
    base = 'http://127.0.0.1:12048'
    cookies = http.cookiejar.CookieJar()
    client = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cookies))
    def request(path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(base + path, data=data, headers={'Content-Type': 'application/json'})
        return json.load(client.open(req, timeout=20))
    if cfg.get('ADMIN_AUTH_ENABLED', 'false').lower() == 'true':
        request('/api/auth/login', {'username': cfg.get('ADMIN_USERNAME', 'admin'), 'password': cfg['ADMIN_PASSWORD']})
    switched = False
    blocked = False
    try:
        # This include is installed only in this service's existing HTTPS server.
        blocked = True
        write(MAINTENANCE, 'if ($request_method = POST) { return 503; }\n')
        run('nginx', '-t')
        run('systemctl', 'reload', 'nginx')
        deadline = time.monotonic() + 1800
        while True:
            status = request('/api/status')
            active = int(status.get('active_requests', 0))
            database = ROOT / 'data/runtime/media-tasks.db'
            if database.exists():
                with sqlite3.connect('file:' + str(database) + '?mode=ro', uri=True) as db:
                    active += db.execute("SELECT count(*) FROM media_tasks WHERE status IN ('queued','in_progress')").fetchone()[0]
            if not active:
                break
            if time.monotonic() >= deadline:
                raise RuntimeError('Existing generation tasks did not drain within 30 minutes')
            time.sleep(5)
        for source in (ROOT / 'data/runtime').glob('*.db'):
            with sqlite3.connect(source) as db, sqlite3.connect(backup / source.name) as dest:
                db.backup(dest)
        if (ROOT / 'data/auth').exists():
            shutil.copytree(ROOT / 'data/auth', backup / 'auth')
        # Staged S3 credentials stay on the server; never enter the workflow.
        staged = envfile(ROOT / 'r2.env')
        if staged:
            lines = [line for line in old_env.splitlines() if line.partition('=')[0] not in staged]
            lines.extend(key + '=' + value for key, value in staged.items())
            write(settings, '\n'.join(lines) + '\n')
        new_compose, count = re.subn(r'(?m)^(    image:) .+$', r'\1 ' + image, old_compose)
        if count != 1:
            raise RuntimeError('Unexpected service image configuration')
        if 'pull_policy:' not in new_compose:
            new_compose = new_compose.replace('    image: ' + image, '    image: ' + image + '\n    pull_policy: never')
        write(compose, new_compose)
        switched = True
        run('docker', 'compose', '-f', str(compose), 'up', '-d', '--no-deps', '--no-build', 'aistudio2api')
        healthy = False
        for _ in range(90):
            try:
                if urllib.request.urlopen(base + '/health', timeout=5).status == 200:
                    healthy = True
                    break
            except Exception:
                pass
            time.sleep(2)
        if not healthy:
            raise RuntimeError('Updated service failed health verification')
        # HTTP readiness precedes account runtime initialization. Reauthenticate
        # after restart and wait for the management API before checking media APIs.
        cookies = http.cookiejar.CookieJar()
        client = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cookies))
        api_available = False
        for _ in range(90):
            try:
                if cfg.get('ADMIN_AUTH_ENABLED', 'false').lower() == 'true':
                    request('/api/auth/login', {'username': cfg.get('ADMIN_USERNAME', 'admin'), 'password': cfg['ADMIN_PASSWORD']})
                status = request('/api/status')
                # A fresh deployment can have no Google accounts yet. The
                # management UI and API are still ready in that state.
                if status.get('state') in ('STOPPED', 'RUNNING'):
                    api_available = True
                    break
            except Exception:
                pass
            time.sleep(2)
        if not api_available:
            raise RuntimeError('Updated management API failed readiness verification')
        # Check the actual API, not just the container state. A fresh instance
        # without configured accounts may legitimately return service_stopped.
        current = envfile(settings)
        req = urllib.request.Request(base + '/v1/videos', headers={'Authorization': 'Bearer ' + current['PROXY_API_KEY'].split(',')[0]})
        try:
            with urllib.request.urlopen(req, timeout=20) as response:
                if response.status != 200:
                    raise RuntimeError('Media API returned an unexpected status')
        except urllib.error.HTTPError as error:
            if error.code != 503:
                raise RuntimeError('Media API is unavailable') from error
        manifest = {'revision': revision, 'image': image, 'image_id': digest, 'archive_sha256': archive_digest, 'domain': 'aistudio.aicodeme.xyz', 'backup': str(backup), 'deployed_at': stamp}
        write(ROOT / 'media-deployment.json', json.dumps(manifest, indent=2) + '\n')
        print(json.dumps(manifest))
    except Exception:
        if switched:
            write(compose, old_compose)
            write(settings, old_env)
            run('docker', 'compose', '-f', str(compose), 'up', '-d', '--no-deps', '--no-build', 'aistudio2api')
        raise
    finally:
        if blocked:
            write(MAINTENANCE, '')
            run('nginx', '-t')
            run('systemctl', 'reload', 'nginx')


if __name__ == '__main__':
    try:
        main()
    except Exception as error:
        # Requests and command failures may embed private credentials in their details.
        print('Deployment failed: ' + type(error).__name__, file=sys.stderr)
        sys.exit(1)

#!/usr/bin/env python3
"""Bounded R2/CDN smoke test; touches only one newly generated verification key."""
import base64
import datetime
import hashlib
import hmac
import json
from pathlib import Path
import urllib.error
import urllib.parse
import urllib.request
import uuid
import xml.etree.ElementTree as ET


def main():
    env = {}
    for line in Path('/opt/aistudio2api/r2.env').read_text().splitlines():
        if '=' in line and not line.startswith('#'):
            key, value = line.split('=', 1)
            env[key] = value.strip()
    endpoint = env['R2_ENDPOINT'].rstrip('/')
    host = urllib.parse.urlparse(endpoint).netloc
    object_key = 'aistudio2api/images/verification/' + uuid.uuid4().hex + '.png'
    uri = '/' + urllib.parse.quote(env['R2_BUCKET'], safe='') + '/' + urllib.parse.quote(object_key, safe='/')
    data = base64.b64decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=')
    def request(method, body=b''):
        now = datetime.datetime.now(datetime.timezone.utc)
        date, timestamp = now.strftime('%Y%m%d'), now.strftime('%Y%m%dT%H%M%SZ')
        digest = hashlib.sha256(body).hexdigest()
        headers = {'host': host, 'x-amz-content-sha256': digest, 'x-amz-date': timestamp}
        if method == 'PUT':
            headers['content-type'] = 'image/png'
            headers['cache-control'] = 'no-store'
        signed = ';'.join(sorted(headers))
        canonical_headers = ''.join(k + ':' + headers[k] + '\n' for k in sorted(headers))
        canonical = '\n'.join([method, uri, '', canonical_headers, signed, digest])
        scope = date + '/auto/s3/aws4_request'
        to_sign = 'AWS4-HMAC-SHA256\n' + timestamp + '\n' + scope + '\n' + hashlib.sha256(canonical.encode()).hexdigest()
        key = ('AWS4' + env['R2_SECRET_ACCESS_KEY']).encode()
        for part in [date, 'auto', 's3', 'aws4_request']:
            key = hmac.new(key, part.encode(), hashlib.sha256).digest()
        signature = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
        headers['Authorization'] = 'AWS4-HMAC-SHA256 Credential=' + env['R2_ACCESS_KEY_ID'] + '/' + scope + ', SignedHeaders=' + signed + ', Signature=' + signature
        req = urllib.request.Request(endpoint + uri, data=body if method == 'PUT' else None, method=method, headers=headers)
        return urllib.request.urlopen(req, timeout=30)
    uploaded = False
    try:
        with request('PUT', data) as response:
            if response.status != 200:
                raise RuntimeError('PUT failed')
        uploaded = True
        with request('HEAD') as response:
            if int(response.headers.get('Content-Length', -1)) != len(data):
                raise RuntimeError('R2 length mismatch')
        public = env['R2_PUBLIC_BASE_URL'].rstrip('/') + '/' + object_key
        with urllib.request.urlopen(public, timeout=30) as response:
            actual = response.read()
            if actual != data or response.headers.get_content_type() != 'image/png':
                raise RuntimeError('CDN content mismatch')
            cache_control = response.headers.get('Cache-Control')
        print(json.dumps({'r2_put_head': 'passed', 'cdn_content_hash': 'passed', 'cache_control': cache_control, 'bytes': len(data)}))
    except urllib.error.HTTPError as error:
        code = 'HTTP_' + str(error.code)
        try:
            code = ET.fromstring(error.read()).findtext('Code') or code
        except ET.ParseError:
            pass
        print(json.dumps({'r2_test': 'failed', 'code': code}))
        raise SystemExit(1)
    finally:
        if uploaded:
            with request('DELETE'):
                pass


if __name__ == '__main__':
    main()

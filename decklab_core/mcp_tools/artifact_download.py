"""Read bounded bytes from the station's authenticated artifact download route."""
import base64
from http.client import HTTPException
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.request import urlopen

from decklabctl import ClientError, artifact_download_request

from . import bounded


def read_download(client, artifact_id, offset, limit):
    bounded(offset, 0, 10 ** 18 - 1, 'offset')
    bounded(limit, 1, 65536, 'limit')
    artifact = client.get('/api/artifact', id=artifact_id)['artifact']
    if artifact['direction'] != 'download' or artifact['state'] != 'available':
        raise ClientError('Download artifact is unavailable', status=409)
    size = artifact['size']
    if offset > size:
        raise ClientError('Byte offset is outside the artifact', status=416)
    length = min(limit, size - offset)
    data = b''
    if length:
        last = offset + length - 1
        request = artifact_download_request(client, artifact_id, byte_range=(offset, last))
        try:
            with urlopen(request, timeout=client.timeout) as response:
                if (response.status != 206 or response.headers.get('Content-Length') != str(length)
                        or response.headers.get('Content-Range') != f'bytes {offset}-{last}/{size}'):
                    raise ClientError('Download range does not match artifact metadata', status=502)
                data = response.read(length)
        except HTTPError as error:
            error.close()
            raise ClientError('Artifact range request failed', status=error.code) from error
        except (URLError, OSError, HTTPException) as error:
            raise ClientError('Artifact range response was interrupted', status=502) from error
        if len(data) != length:
            raise ClientError('Artifact range response was incomplete', status=502)
    end = offset + length
    return {'artifact_id': artifact_id, 'offset': offset, 'next_offset': end, 'size': size,
            'sha256': artifact['sha256'], 'data_b64': base64.b64encode(data).decode('ascii'),
            'more': end < size}


def register_artifact_download_tool(server, get_client, Context, read_only, call):
    def read(artifact_id, device, offset, limit, token=None):
        return read_download(get_client(token, device or None), artifact_id, offset, limit)

    @server.tool(annotations=read_only, structured_output=True)
    def read_download_artifact(artifact_id: str, ctx: Context, device: str = '', offset: int = 0,
                               limit: int = 32768) -> dict[str, Any]:
        """Read up to 65536 bytes from an authorized completed download or backup. Decode data_b64 and follow next_offset while more is true. SHA-256 covers the whole file. Use get_artifact.download_path for large downloads."""
        return call(ctx, read, artifact_id=artifact_id, device=device, offset=offset, limit=limit)

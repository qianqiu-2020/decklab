"""Framing for requests to the workstation ADB server."""


def read_exact(sock, length):
    data = bytearray()
    while len(data) < length:
        try:
            chunk = sock.recv(length - len(data))
        except TimeoutError as error:
            raise ConnectionError('ADB 数据接收超时') from error
        if not chunk:
            raise ConnectionError('ADB USB 连接已断开')
        data.extend(chunk)
    return bytes(data)


def request(sock, service):
    payload = service.encode()
    sock.sendall(('%04x' % len(payload)).encode() + payload)
    status = read_exact(sock, 4)
    if status == b'FAIL':
        try:
            length = int(read_exact(sock, 4), 16)
        except ValueError as error:
            raise ConnectionError('ADB 返回了无效错误长度') from error
        raise ConnectionError(read_exact(sock, length).decode(errors='replace'))
    if status != b'OKAY':
        raise ConnectionError('ADB 未确认连接')

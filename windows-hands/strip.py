"""Compares two pictures of one line of the screen. PNG as Windows-MCP sends it (8 bits, not interlaced), read without a library."""
import struct
import zlib

CHANNELS = {0: 1, 2: 3, 4: 2, 6: 4}


def rows(png):
    """(bytes of one pixel, [one bytearray for each row]). ValueError for anything else than such a picture."""
    if not png or png[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError("no picture")
    at, head, data = 8, None, b""
    while at + 8 <= len(png):
        size, kind = struct.unpack(">I4s", png[at:at + 8])
        body = png[at + 8:at + 8 + size]
        head = body if kind == b"IHDR" else head
        data += body if kind == b"IDAT" else b""
        at += size + 12
    try:
        width, height, depth, colour, _, _, interlaced = struct.unpack(">IIBBBBB", head)
        n, raw = CHANNELS[colour], zlib.decompress(data)
    except (TypeError, KeyError, struct.error, zlib.error):
        raise ValueError("a picture of another kind")
    if depth != 8 or interlaced or len(raw) != height * (width * n + 1):
        raise ValueError("a picture of another kind")
    out, up = [], bytearray(width * n)
    for y in range(height):
        start = y * (width * n + 1)
        how, row = raw[start], bytearray(raw[start + 1:start + 1 + width * n])
        for i in range(len(row)):
            left, over = row[i - n] if i >= n else 0, up[i]
            if how == 1:
                row[i] = (row[i] + left) & 255
            elif how == 2:
                row[i] = (row[i] + over) & 255
            elif how == 3:
                row[i] = (row[i] + (left + over) // 2) & 255
            elif how == 4:
                corner = up[i - n] if i >= n else 0
                guess = left + over - corner
                near = min((abs(guess - left), 0, left), (abs(guess - over), 1, over), (abs(guess - corner), 2, corner))[2]
                row[i] = (row[i] + near) & 255
            elif how:
                raise ValueError("a picture of another kind")
        out.append(row)
        up = row
    return n, out


def changed_columns(one, two):
    (n, a), (m, b) = rows(one), rows(two)
    if n != m or not a or len(a) != len(b) or len(a[0]) != len(b[0]):
        raise ValueError("two pictures of different size")
    return sum(any(x[i:i + n] != y[i:i + n] for x, y in zip(a, b)) for i in range(0, len(a[0]), n))

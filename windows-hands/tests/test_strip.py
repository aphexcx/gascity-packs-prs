"""Pictures of one line of the screen: every way in which a PNG stores its rows, and what is no such picture."""
import random
import struct
import sys
import unittest
import zlib
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE.parent), str(HERE)]

import strip  # noqa: E402
from fake_pc import png  # noqa: E402


def store(rows, n, how):
    """Stores rows with one of the five filters, by the words of the PNG standard."""
    def near(a, b, c):
        p = a + b - c
        d = abs(p - a), abs(p - b), abs(p - c)
        return a if d[0] <= d[1] and d[0] <= d[2] else b if d[1] <= d[2] else c
    data, up = b"", bytes(len(rows[0]))
    for row in rows:
        out = []
        for i, x in enumerate(row):
            a, b, c = row[i - n] if i >= n else 0, up[i], up[i - n] if i >= n else 0
            out.append((x - (0, a, b, (a + b) // 2, near(a, b, c))[how]) & 255)
        data += bytes([how]) + bytes(out)
        up = row

    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))
    head = struct.pack(">IIBBBBB", len(rows[0]) // n, len(rows), 8, {1: 0, 2: 4, 3: 2, 4: 6}[n], 0, 0, 0)
    packed = zlib.compress(data)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", head) + chunk(b"IDAT", packed[:7]) + chunk(b"IDAT", packed[7:]) + chunk(b"IEND", b"")


class Strip(unittest.TestCase):
    def test_every_filter_and_every_kind_of_pixel(self):
        random.seed(257)
        for n in (1, 2, 3, 4):
            rows = [bytes(random.randrange(256) for _ in range(9 * n)) for _ in range(5)]
            for how in range(5):
                got, back = strip.rows(store(rows, n, how))
                self.assertEqual((got, [bytes(x) for x in back]), (n, rows), (n, how))

    def test_columns_not_pixels_are_counted(self):
        white = [255] * 30
        self.assertEqual(strip.changed_columns(png(white, 9), png(white, 9)), 0)
        self.assertEqual(strip.changed_columns(png(white, 9), png([0] * 5 + white[5:], 9)), 5)

    def test_what_is_no_such_picture(self):
        good = png([255] * 30)
        for bad in (None, b"", b"\x89PNG the screen", good[:40], good.replace(b"IDAT", b"IDAX"), png([255] * 31), png([255] * 30, 3)):
            with self.assertRaises(ValueError):
                strip.changed_columns(good, bad)


if __name__ == "__main__":
    unittest.main()

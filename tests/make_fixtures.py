#!/usr/bin/env python3
"""Generate real test fixtures containing EXIF/GPS/XMP/IPTC/comments.

The generated files are committed under tests/fixtures and used by both Go
unit tests and integration tests. They are intentionally small.
"""
import io
import os
import struct
import subprocess
import zlib
from pathlib import Path

from PIL import Image, ImageDraw
import piexif

ROOT = Path(__file__).resolve().parent
OUT = ROOT / "fixtures"
OUT.mkdir(parents=True, exist_ok=True)


def jpeg_with_metadata():
    img = Image.new("RGB", (320, 200), (30, 160, 140))
    d = ImageDraw.Draw(img)
    for x in range(0, 320, 20):
        d.rectangle([x, 0, x + 9, 200], fill=(45 + x % 120, 190, 150))
    d.rectangle([20, 20, 140, 90], fill=(255, 196, 80))
    buf = io.BytesIO()
    img.save(buf, "JPEG", quality=92)
    base = buf.getvalue()

    thumb = io.BytesIO()
    img.resize((32, 20)).save(thumb, "JPEG", quality=60)
    exif = {
        "0th": {
            piexif.ImageIFD.Make: b"SecretPhoneMaker",
            piexif.ImageIFD.Model: b"SecretModelX",
            piexif.ImageIFD.Software: b"SecretEditor 9.9",
            piexif.ImageIFD.Artist: b"Alice Private",
            piexif.ImageIFD.Copyright: b"Private Copyright",
            piexif.ImageIFD.ImageDescription: b"Secret description",
            piexif.ImageIFD.Orientation: 1,
        },
        "Exif": {
            piexif.ExifIFD.DateTimeOriginal: b"2024:05:06 07:08:09",
            piexif.ExifIFD.DateTimeDigitized: b"2024:05:06 07:08:09",
            piexif.ExifIFD.LensModel: b"SecretLens 24mm",
            piexif.ExifIFD.BodySerialNumber: b"SN-SECRET-12345",
            piexif.ExifIFD.OffsetTimeOriginal: b"+08:00",
        },
        "GPS": {
            piexif.GPSIFD.GPSLatitudeRef: b"N",
            piexif.GPSIFD.GPSLatitude: ((39, 1), (54, 1), (1512, 100)),
            piexif.GPSIFD.GPSLongitudeRef: b"E",
            piexif.GPSIFD.GPSLongitude: ((116, 1), (24, 1), (2664, 100)),
            piexif.GPSIFD.GPSAltitudeRef: 0,
            piexif.GPSIFD.GPSAltitude: (4321, 100),
            piexif.GPSIFD.GPSDateStamp: b"2024:05:06",
            piexif.GPSIFD.GPSTimeStamp: ((7, 1), (8, 1), (9, 1)),
        },
        "1st": {},
        "thumbnail": thumb.getvalue(),
    }
    outbuf = io.BytesIO(); piexif.insert(piexif.dump(exif), base, outbuf); jpg = outbuf.getvalue()

    xmp = (
        b"http://ns.adobe.com/xap/1.0/\x00"
        b'<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?>'
        b'<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">'
        b'<rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:exif="http://ns.adobe.com/exif/1.0/">'
        b"<dc:creator><rdf:Seq><rdf:li>SecretXMPAuthor</rdf:li></rdf:Seq></dc:creator>"
        b"<dc:description>SecretXMPDescription</dc:description>"
        b"<exif:GPSLatitude>39,54.1512N</exif:GPSLatitude>"
        b"</rdf:Description></rdf:RDF></x:xmpmeta><?xpacket end=\"w\"?>"
    )
    # Photoshop APP13 with IPTC dataset (2:05 Object Name, 2:80 By-line)
    iptc = b"\x1c\x02\x05\x00\x0bSecretIPTC" + b"\x1c\x02\x50\x00\x0cSecretAuthor"
    ps = b"Photoshop 3.0\x00" + b"8BIM\x04\x04\x00\x00" + struct.pack(">I", len(iptc)) + iptc
    segs = b""
    for marker, payload in [(0xE1, xmp), (0xED, ps), (0xFE, b"SecretComment")]:
        segs += bytes([0xFF, marker]) + struct.pack(">H", len(payload) + 2) + payload
    out = jpg[:2] + segs + jpg[2:]
    (OUT / "privacy.jpg").write_bytes(out)
    (OUT / "privacy_base.jpg").write_bytes(base)


def orientation_jpeg():
    img = Image.new("RGB", (120, 80), (240, 240, 240))
    d = ImageDraw.Draw(img)
    d.rectangle([0, 0, 59, 79], fill=(220, 40, 40))    # left red
    d.rectangle([60, 0, 119, 79], fill=(40, 80, 220))  # right blue
    buf = io.BytesIO()
    img.save(buf, "JPEG", quality=95)
    exif = {"0th": {piexif.ImageIFD.Orientation: 6}, "Exif": {}, "GPS": {}, "1st": {}}
    outbuf = io.BytesIO(); piexif.insert(piexif.dump(exif), buf.getvalue(), outbuf); out = outbuf.getvalue()
    (OUT / "orientation6.jpg").write_bytes(out)


def png_chunk(typ, data):
    return struct.pack(">I", len(data)) + typ + data + struct.pack(">I", zlib.crc32(typ + data) & 0xFFFFFFFF)


def png_with_metadata():
    img = Image.new("RGBA", (64, 64), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    d.rectangle([8, 8, 55, 55], fill=(45, 212, 191, 255))
    d.ellipse([20, 20, 43, 43], fill=(255, 255, 255, 0))
    buf = io.BytesIO()
    img.save(buf, "PNG")
    raw = buf.getvalue()
    sig, rest = raw[:8], raw[8:]
    chunks = []
    i = 0
    while i < len(rest):
        ln = struct.unpack(">I", rest[i:i + 4])[0]
        typ = rest[i + 4:i + 8]
        chunk = rest[i:i + 12 + ln]
        i += 12 + ln
        if typ == b"IEND":
            chunks.append(png_chunk(b"tEXt", b"Author\x00SecretPNGText"))
            chunks.append(png_chunk(b"iTXt", b"Comment\x00\x00\x00\x00\x00SecretITXt"))
            chunks.append(png_chunk(b"tIME", struct.pack(">HBBBBB", 2024, 5, 6, 7, 8, 9)))
            chunks.append(png_chunk(b"eXIf", b"MM\x00\x2a\x00\x00\x00\x08\x00\x00"))
            chunks.append(png_chunk(b"prVt", b"SecretPrivateChunk"))
        chunks.append(chunk)
    (OUT / "alpha.png").write_bytes(sig + b"".join(chunks))


def animated_gif():
    frames = []
    colors = [(230, 60, 60), (60, 200, 120), (70, 110, 230)]
    for c in colors:
        im = Image.new("RGB", (40, 40), c)
        d = ImageDraw.Draw(im)
        d.rectangle([0, 0, 12, 12], fill=(255, 255, 255))
        frames.append(im)
    buf = io.BytesIO()
    frames[0].save(
        buf,
        "GIF",
        save_all=True,
        append_images=frames[1:],
        duration=[100, 200, 300],
        loop=0,
        disposal=2,
    )
    raw = buf.getvalue()
    assert raw[-1] == 0x3B
    body = raw[:-1]
    # Comment extension + XMP application extension.
    comment = b"\x21\xFE" + bytes([16]) + b"SecretGIFComment" + b"\x00"
    xmp_data = b"<x:xmpmeta xmlns:x=\"adobe:ns:meta/\">SecretGIFXMP</x:xmpmeta>"
    xmp = b"\x21\xFF\x0B" + b"XMP DataXMP" + bytes([len(xmp_data)]) + xmp_data + b"\x00"
    (OUT / "anim.gif").write_bytes(body + comment + xmp + b"\x3B")


def webp_fixtures():
    env = dict(os.environ)
    subprocess.run(["cwebp", "-quiet", "-q", "90", "-alpha_q", "100", str(OUT / "alpha.png"), "-o", str(OUT / "alpha_plain.webp")], check=True, env=env)
    exif = b"Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x00" + b"SecretWebPEXIF"
    xmp = b'<x:xmpmeta xmlns:x="adobe:ns:meta/">SecretWebPXMP</x:xmpmeta>'
    (OUT / "exif.bin").write_bytes(exif)
    (OUT / "xmp.bin").write_bytes(xmp)
    def add_meta(src, dst):
        tmp = OUT / (src.stem + "_exif.webp")
        subprocess.run(["webpmux", "-set", "exif", str(OUT / "exif.bin"), str(src), "-o", str(tmp)], check=True)
        subprocess.run(["webpmux", "-set", "xmp", str(OUT / "xmp.bin"), str(tmp), "-o", str(dst)], check=True)
        tmp.unlink(missing_ok=True)
    add_meta(OUT / "alpha_plain.webp", OUT / "alpha.webp")
    subprocess.run(["gif2webp", "-quiet", "-q", "80", "-metadata", "none", str(OUT / "anim.gif"), "-o", str(OUT / "anim_plain.webp")], check=True)
    add_meta(OUT / "anim_plain.webp", OUT / "anim.webp")
    for f in ["alpha_plain.webp", "anim_plain.webp", "exif.bin", "xmp.bin"]:
        (OUT / f).unlink(missing_ok=True)


def avif_fixture():
    try:
        subprocess.run(
            ["ffmpeg", "-y", "-loglevel", "error", "-i", str(OUT / "privacy_base.jpg"), "-frames:v", "1", str(OUT / "sample.avif")],
            check=True,
        )
    except Exception as e:
        print("skip avif:", e)


if __name__ == "__main__":
    jpeg_with_metadata()
    orientation_jpeg()
    png_with_metadata()
    animated_gif()
    webp_fixtures()
    avif_fixture()
    for p in sorted(OUT.iterdir()):
        print(p.name, p.stat().st_size)

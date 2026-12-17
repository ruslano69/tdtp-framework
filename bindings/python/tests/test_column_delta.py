"""Read real tdtpcli --columnar --compress --column-delta output via libtdtp."""
from pathlib import Path
from xml.etree import ElementTree

import pytest

from tdtp import Tdtp


@pytest.mark.parametrize("codec", ("zstd", "kanzi"))
def test_column_delta_packet(codec):
    path = Path(__file__).parent / "testdata" / f"events_delta_{codec}.tdtp.xml"
    blob = path.read_bytes()
    data = ElementTree.fromstring(blob).find("Data")
    assert data is not None
    assert data.get("layout") == "columns"
    assert data.get("compression") == f"{codec}-col-delta-v1"

    labels = ("смена 1 | участок", "line\nbreak", "")
    expected = [[str(10001 + i), str(90000 - i * 3), labels[i % 3]]
                for i in range(1024)]
    client = Tdtp()
    assert client.read(str(path))["data"] == expected
    assert client.parse_bytes(blob)["data"] == expected
    with client.direct.D_read_ctx(str(path)) as packet:
        assert packet.get_rows() == expected
    with client.direct.D_parse_bytes_ctx(blob) as packet:
        assert packet.get_rows() == expected
    verification = client.verify(str(path))
    assert verification["ok"] and verification["has_integrity"]

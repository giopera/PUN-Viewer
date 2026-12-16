from punviewer.conflate import Cand, canon_operator, classify, operator_similarity, socket_overlap, tag_diff


def test_operator_aliases():
    assert canon_operator("ENEL X WAY ITALIA SRL") == "enelx"
    assert canon_operator("Enel X Way") == "enelx"
    assert canon_operator("BEC") == "becharge"
    assert canon_operator("Be Charge") == "becharge"
    assert canon_operator("A2A E.MOBILITY S.R.L.") == "a2a"
    assert canon_operator("Repower Vendita Italia SpA") == "repower"


def test_operator_similarity():
    assert operator_similarity({"operator": "ENEL X WAY ITALIA SRL"}, {"operator": "Enel X"}) == 1.0
    assert operator_similarity({"operator": "EWIVA SRL"}, {"network": "Ewiva"}) == 1.0
    assert operator_similarity({"operator": "EWIVA SRL"}, {"operator": "Tesla"}) == 0.0
    assert operator_similarity({"operator": "EWIVA SRL"}, {}) is None


def test_sockets():
    pun = {"socket:type2": "2", "socket:type2:output": "22 kW"}
    assert socket_overlap(pun, {"socket:type2": "2"}) == 1.0
    assert socket_overlap(pun, {"socket:chademo": "1"}) == 0.0
    assert socket_overlap(pun, {"socket:type2_cable": "1"}) == 1.0
    assert socket_overlap(pun, {}) is None


def test_tag_diff_normalises_power():
    pun = {"operator": "ENEL X WAY ITALIA SRL", "charging_station:output": "22 kW", "capacity": "2"}
    osm = {"operator": "Enel X", "charging_station:output": "22kW", "capacity": "4"}
    assert tag_diff(pun, osm) == {"capacity": ["2", "4"]}


def _c(dist, op=None, sock=None, ref=False):
    return Cand("p", ("n", 1), dist, op, sock, ref, 0)


def test_classify():
    assert classify(_c(10, ref=True), 50, False) == "ref"
    assert classify(_c(10, op=1.0), 50, False) == "exact"
    assert classify(_c(10), 50, False) == "near"
    assert classify(_c(10, op=0.0), 50, False) == "conflict"
    assert classify(_c(10, op=1.0, sock=0.0), 50, False) == "exact"
    assert classify(_c(10, sock=0.0), 50, False) == "conflict"
    assert classify(_c(10, op=1.0), 50, True) == "ambiguous"
    assert classify(_c(120, op=1.0, sock=1.0), 50, False) == "probable"
    assert classify(_c(120), 50, False) is None
    assert classify(_c(120, op=0.0), 50, False) is None

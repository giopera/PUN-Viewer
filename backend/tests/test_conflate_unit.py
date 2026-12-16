from punviewer.conflate import Cand, evse_cores, canon_operator, classify, compare_value, operator_similarity, socket_overlap, tag_check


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


def test_tag_check_states():
    pun = {"operator": "ENEL X WAY ITALIA SRL", "charging_station:output": "22 kW", "capacity": "2"}
    osm = {"operator": "Enel X", "charging_station:output": "22kW", "capacity": "4"}
    status, diff = tag_check(pun, osm)
    assert status == "ok" and diff["capacity"][2] == "fewer"
    status, diff = tag_check({"capacity": "4"}, {"capacity": "2"})
    assert status == "conflict"
    status, diff = tag_check({"operator": "EWIVA SRL", "socket:type2": "2"}, {"operator": "Tesla"})
    assert status == "conflict" and diff["operator"][2] == "conflict"
    status, _ = tag_check({"socket:type2": "2"}, {})
    assert status == "missing"
    assert compare_value("opening_hours", "24/7", "Mo-Su 00:00-24:00") in ("same", "equiv")


def _c(dist, op=None, sock=None, ref=False):
    return Cand("p", ("n", 1), dist, op, sock, ref, 0)


def test_classify():
    assert classify(_c(10, ref=True), 50) == "ref"
    assert classify(_c(10, op=1.0), 50) == "near"
    assert classify(_c(10, op=0.0), 50) == "near"
    assert classify(_c(120, op=1.0, sock=1.0), 50) == "probable"
    assert classify(_c(120), 50) is None
    assert classify(_c(120, op=0.0), 50) is None


def test_evse_ids():
    pun = "IT*PLN*EE005658*1;IT*PLN*EE005658*2"
    assert evse_cores(pun) == evse_cores("IT-BEC-EE005658") == {"E005658"}
    assert evse_cores("IT*ENX*E18XP22T5HK1AG00066*1") == evse_cores("18XP22T5HK1AG00066")
    assert compare_value("ref:EU:EVSE", pun, "IT*PLN*EE005658*2;IT*PLN*EE005658*1") == "equiv"
    assert compare_value("ref:EU:EVSE", pun, "IT-BEC-EE005658") == "equiv"
    assert compare_value("ref:EU:EVSE", pun, "IT*PLN*EE000470*1") == "conflict"


def test_punapi_grouping():
    from punviewer import punapi
    loc = {"_id": "L1", "address": "Via Trento, 9", "city": "Solagna", "coordinates": {"latitude": 45.8, "longitude": 11.7},
           "opening_times": {"twentyfourseven": True}}
    ev = lambda n: {"evse_id": f"IT*PLN*EE000470*{n}", "locationId": "L1", "location": loc, "businessName": "BEC",
                    "capabilities": ["RFID_READER"], "connectors": [{"standard": "IEC_62196_T2", "max_electric_power": 22144}]}
    rows = punapi.group([ev(2), {"evse_id": "X", "locationId": "L2", "location": {**loc, "_id": "L2"}, "connectors": []}, ev(1)])
    tags = {r[0]: r[3] for r in rows}["L1"]
    assert tags["capacity"] == "2" and tags["socket:type2"] == "2" and tags["socket:type2:output"] == "22.1 kW"
    assert tags["ref:EU:EVSE"] == "IT*PLN*EE000470*1;IT*PLN*EE000470*2" and tags["opening_hours"] == "24/7"

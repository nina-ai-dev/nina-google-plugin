"""Run with METISC and NINA_NARRATIVES set to a checkout with the ontology."""
import os
import sys
import shutil
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent
sys.path.insert(0, str(Path(os.environ.get("NINA_NARRATIVES", ROOT.parent / "nina-narratives")) / "ontology"))
import joint
import ports

OPERATIONS = {"EVENT": "calendar.create_event", "TODO": "tasks.create_task", "REMOVE": "tasks.complete_task"}  # what carries each verb out


def test_agenda_provider_and_agency(tmp_path):
    model = yaml.safe_load((ROOT / "provider.yaml").read_text())
    folder = ROOT / "domains/agenda"
    assert (folder / "port.rows").read_text() == ports.compiled(folder)
    port = ports.read(folder)
    assert not ports.check(port, folder) and set(port["offers"]) == set(OPERATIONS)
    for verb, row in port["offers"].items():
        op = model["operations"][OPERATIONS[verb]]
        assert op["effect"] == "write" and model["entities"][op["entity"]]["class"] == row["class"]
    for op in model["operations"].values():
        assert op["entity"] in model["entities"]
    catalog = Path(joint.HERE).parent / "devices"
    for unit in ("shared", "iface"):
        (tmp_path / unit).symlink_to(catalog / unit, target_is_directory=True)
    staged = shutil.copytree(folder, tmp_path / "agenda")
    result, _ = joint.run(staged)
    assert result and not [row for row in result if row[1]]


def test_its_adapter_is_its_port():
    """Its adapter is its port (nina-live skills/nina/plugin-writing 4d): port.rows is current, the compiler and her
    checks find nothing wrong, and each of its own tools is named there once, as a read or a deed. (Its CONTROL, a port
    that says one thing otherwise, is nina-live's TestAnAdapterReadAsItsPortIsItsYAML.)"""
    assert (ROOT / "port.rows").read_text() == ports.compiled(ROOT)
    port = ports.read(ROOT)
    assert not ports.check(port, ROOT)
    named = set(port["own"]) | set(port["offers"])
    assert not set(port["own"]) & set(port["offers"])
    tools = {t["name"] for t in yaml.safe_load((ROOT / "plugin.yaml").read_text())["module"]["tools"]}
    own = {t for t in tools if not t.startswith("nina_")}   # her nina_* tools are her skills' own
    assert own == named, (sorted(own - named), sorted(named - own))

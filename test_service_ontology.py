"""Run with METISC and NINA_NARRATIVES set to a checkout with the ontology."""
import os
import sys
import shutil
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent
sys.path.insert(0, str(Path(os.environ.get("NINA_NARRATIVES", ROOT.parent / "nina-narratives")) / "ontology"))
import joint


def test_agenda_provider_and_agency(tmp_path):
    model = yaml.safe_load((ROOT / "ontology.yaml").read_text())
    folder = ROOT / "domains/agenda"
    offers = yaml.safe_load((folder / "bridge.yaml").read_text())["offers"]
    for row in offers.values():
        op = model["operations"][row["operation"]]
        assert op == {"effect": "write", "entity": row["entity"]}
        assert model["entities"][row["entity"]]["class"] == row["class"]
    for op in model["operations"].values():
        assert op["entity"] in model["entities"]
    catalog = Path(joint.HERE).parent / "devices"
    for unit in ("shared", "iface"):
        (tmp_path / unit).symlink_to(catalog / unit, target_is_directory=True)
    staged = shutil.copytree(folder, tmp_path / "agenda")
    result, _ = joint.run(staged)
    assert result and not [row for row in result if row[1]]

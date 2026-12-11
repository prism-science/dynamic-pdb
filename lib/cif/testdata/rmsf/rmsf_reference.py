#!/usr/bin/env python3
"""Independent reference for the residue RMSF of lib/cif (rmsf.go), written from the rule, not the code.

It reads a PDB-format or mmCIF file with the Python standard library only and prints, as JSON, the
RMSF of every residue of the first member that has one:

  - Members: the model frames when the file has more than one; else the alternate location letters
    that every polymer residue carries on a heavy atom. Fewer than two members: no RMSF.
  - Polymer residues: ATOM rows; HETATM rows with a label_seq_id (mmCIF), or, in PDB format, HETATM
    residues between two ATOM residues of their chain or named in its SEQRES. Water never counts.
  - Residues are keyed by label chain, number and type where the row has label numbering, else by
    author chain, number, insertion code and type.
  - Atoms: heavy atoms (element not H or D; with no element, the atom name after its leading digits
    does not start with H or D) of the residues of the first member, matched across members by atom
    name and alternate location letter. With letter members, member k holds the atoms with letter
    k, matched by name, and every atom without a member letter.
  - Per atom: root mean square deviation from the mean position over the members that hold it, at
    least two. No superposition, no weights. Per residue: the unweighted mean over its atoms.

Every value is computed twice, as the deviation from the mean and from all pairwise distances
(RMSF^2 = sum_ij |r_i - r_j|^2 / (2 n^2)); the script fails if the two disagree past 1e-9 A.

Usage: rmsf_reference.py <structure file> [...]  (writes {"<file name>": {"<residue>": rmsf}})
A residue is written "label|<asym>|<seq>|<comp>" or "author|<chain>|<seq>|<ins>|<comp>".
"""

import json
import math
import os
import re
import shlex
import sys

WATER = {"HOH", "WAT", "DOD", "H2O"}


def is_hydrogen(element, atom_name):
    if element in ("H", "D"):
        return True
    if element:
        return False
    name = atom_name.strip().upper().lstrip("0123456789")
    return name.startswith("H") or name.startswith("D")


def cif_value(value):
    return "" if value in ("?", ".") else value


def read_mmcif(path):
    """Rows of _atom_site as dicts: frame, residue key, atom, letter, element, position."""
    with open(path) as handle:
        lines = handle.read().splitlines()
    columns = []
    index = 0
    while index < len(lines):
        if lines[index].strip() == "loop_" and index + 1 < len(lines) and lines[index + 1].startswith("_atom_site."):
            index += 1
            while index < len(lines) and lines[index].startswith("_atom_site."):
                columns.append(lines[index].strip()[len("_atom_site."):].lower())
                index += 1
            break
        index += 1
    tokens = []
    while index < len(lines):
        line = lines[index]
        if line.startswith("#") or line.startswith("loop_") or line.startswith("_") or line.startswith("data_"):
            break
        tokens.extend(shlex.split(line, posix=True))
        index += 1
    rows = [dict(zip(columns, tokens[start:start + len(columns)])) for start in range(0, len(tokens), len(columns))]
    atoms = []
    frame, last_model = -1, None
    for row in rows:
        model = row.get("pdbx_pdb_model_num", "1")
        if model != last_model:
            frame += 1
            last_model = model
        label_seq = cif_value(row.get("label_seq_id", ""))
        group = row.get("group_pdb", "").upper()
        if not (group == "ATOM" or (group == "HETATM" and label_seq)):
            continue
        comp = (cif_value(row.get("label_comp_id", "")) or cif_value(row.get("auth_comp_id", ""))).upper()
        if not comp or comp in WATER:
            continue
        label_asym = cif_value(row.get("label_asym_id", ""))
        if label_asym and label_seq:
            residue = ("label", label_asym, label_seq, comp)
        else:
            chain = cif_value(row.get("auth_asym_id", "")) or label_asym
            seq = cif_value(row.get("auth_seq_id", "")) or label_seq
            residue = ("author", chain, seq, cif_value(row.get("pdbx_pdb_ins_code", "")), comp)
        try:
            position = tuple(float(row["cartn_" + axis]) for axis in "xyz")
        except (KeyError, ValueError):
            continue
        atoms.append({
            "frame": frame,
            "residue": residue,
            "atom": cif_value(row.get("label_atom_id", "")) or cif_value(row.get("auth_atom_id", "")),
            "letter": cif_value(row.get("label_alt_id", "")),
            "element": cif_value(row.get("type_symbol", "")).upper(),
            "position": position,
        })
    return atoms, frame + 1


def read_pdb(path):
    """Polymer atoms of a PDB-format file, with the in-chain HETATM rule, frame by frame."""
    with open(path) as handle:
        lines = handle.read().splitlines()
    seqres = {}
    for line in lines:
        if line.startswith("SEQRES"):
            seqres.setdefault(line[11:12].strip(), set()).update(name.upper() for name in line[19:70].split())
    models = []
    current = None
    for line in lines:
        record = line[:6].strip()
        if record == "MODEL":
            if current:
                models.append(current)
            current = []
        elif record == "ENDMDL":
            if current:
                models.append(current)
            current = None
        elif record in ("ATOM", "HETATM", "TER"):
            if current is None:
                current = []
            current.append(line)
    if current:
        models.append(current)
    atoms = []
    for frame, model_lines in enumerate(models):
        # A HETATM row counts when an ATOM row of its chain comes before and after it (before the
        # chain's TER), or when the chain's SEQRES names its residue.
        kept = []
        pending = {}
        seen_atom = set()
        terminated = set()
        for line in model_lines:
            record = line[:6].strip()
            chain = line[21:22].strip()
            if record == "TER":
                for held, after_atom in pending.pop(chain, []):
                    if held[17:20].strip().upper() in seqres.get(chain, set()):
                        kept.append(held)
                terminated.add(chain)
                continue
            comp = line[17:20].strip().upper()
            if not comp or comp in WATER or not line[22:26].strip():
                continue
            if record == "ATOM":
                terminated.discard(chain)
                for held, after_atom in pending.pop(chain, []):
                    if after_atom or held[17:20].strip().upper() in seqres.get(chain, set()):
                        kept.append(held)
                seen_atom.add(chain)
                kept.append(line)
            elif chain not in terminated:
                pending.setdefault(chain, []).append((line, chain in seen_atom))
        for chain, held_lines in pending.items():
            for held, after_atom in held_lines:
                if held[17:20].strip().upper() in seqres.get(chain, set()):
                    kept.append(held)
        for line in kept:
            try:
                position = (float(line[30:38]), float(line[38:46]), float(line[46:54]))
            except ValueError:
                continue
            atoms.append({
                "frame": frame,
                "residue": ("author", line[21:22].strip(), line[22:26].strip(), line[26:27].strip(), line[17:20].strip().upper()),
                "atom": line[12:16].strip(),
                "letter": line[16:17].strip(),
                "element": line[76:78].strip().upper(),
                "position": position,
            })
    return atoms, len(models)


def deviation_from_mean(positions):
    n = len(positions)
    mean = [sum(position[axis] for position in positions) / n for axis in range(3)]
    return math.sqrt(sum((position[axis] - mean[axis]) ** 2 for position in positions for axis in range(3)) / n)


def deviation_pairwise(positions):
    n = len(positions)
    total = 0.0
    for left in positions:
        for right in positions:
            total += sum((left[axis] - right[axis]) ** 2 for axis in range(3))
    return math.sqrt(total / (2 * n * n))


def spread(positions):
    by_mean = deviation_from_mean(positions)
    by_pairs = deviation_pairwise(positions)
    if abs(by_mean - by_pairs) > 1e-9:
        raise SystemExit(f"the two RMSF formulas disagree: {by_mean} vs {by_pairs}")
    return by_mean


def residue_rmsf(path):
    atoms, frames = read_pdb(path) if path.endswith(".pdb") else read_mmcif(path)
    atoms = [atom for atom in atoms if not is_hydrogen(atom["element"], atom["atom"])]
    first = [atom for atom in atoms if atom["frame"] == 0]
    residues = []
    for atom in first:
        if atom["residue"] not in residues:
            residues.append(atom["residue"])
    values = {}
    if frames > 1:
        # Positions per (residue, atom, letter) per frame; the first row of a frame wins.
        positions = {}
        for atom in atoms:
            key = (atom["residue"], atom["atom"], atom["letter"])
            positions.setdefault(key, {}).setdefault(atom["frame"], atom["position"])
        first_keys = []
        for atom in first:
            key = (atom["residue"], atom["atom"], atom["letter"])
            if key not in first_keys:
                first_keys.append(key)
        for residue in residues:
            per_atom = [spread(list(positions[key].values())) for key in first_keys if key[0] == residue and len(positions[key]) >= 2]
            if per_atom:
                values[residue] = sum(per_atom) / len(per_atom)
        return values
    letters_by_residue = {residue: set() for residue in residues}
    for atom in first:
        if atom["letter"]:
            letters_by_residue[atom["residue"]].add(atom["letter"])
    members = set.intersection(*letters_by_residue.values()) if residues else set()
    if len(members) < 2:
        return values
    for residue in residues:
        own = [atom for atom in first if atom["residue"] == residue]
        per_atom = []
        names_with_members = []
        for atom in own:
            if atom["letter"] in members and atom["atom"] not in names_with_members:
                names_with_members.append(atom["atom"])
        for atom in own:
            if atom["letter"] in members:
                continue
            if atom["letter"] == "" and atom["atom"] in names_with_members:
                continue
            per_atom.append(0.0)
        for name in names_with_members:
            shared = next((atom["position"] for atom in own if atom["atom"] == name and atom["letter"] == ""), None)
            member_positions = []
            for letter in sorted(members):
                held = next((atom["position"] for atom in own if atom["atom"] == name and atom["letter"] == letter), None)
                if held is not None:
                    member_positions.append(held)
                elif shared is not None:
                    member_positions.append(shared)
            if len(member_positions) >= 2:
                per_atom.append(spread(member_positions))
        if per_atom:
            values[residue] = sum(per_atom) / len(per_atom)
    return values


def main(paths):
    result = {}
    for path in paths:
        values = residue_rmsf(path)
        result[os.path.basename(path)] = {"|".join(residue): round(value, 9) for residue, value in values.items()}
    json.dump(result, sys.stdout, indent=1, sort_keys=True)
    sys.stdout.write("\n")


if __name__ == "__main__":
    if len(sys.argv) < 2 or any(re.match(r"^-", argument) for argument in sys.argv[1:]):
        raise SystemExit(__doc__)
    main(sys.argv[1:])

"""Считает метрики графа и раскладку и сохраняет их в таблицу metrics (для веб-интерфейса).

    python metrics.py

Запускать после каждого crawl / dedup.
"""

import math
import os

import networkx as nx
import psycopg
from dotenv import load_dotenv

from export_gexf import ROOT, add_metrics, load_graph


def renumber_communities(g: nx.DiGraph) -> None:
    """Сообщества по убыванию размера: 0 — самое большое (стабильные цвета в интерфейсе)."""
    sizes = {}
    for _, d in g.nodes(data=True):
        sizes[d["community"]] = sizes.get(d["community"], 0) + 1
    order = {c: i for i, (c, _) in enumerate(sorted(sizes.items(), key=lambda x: -x[1]))}
    for n in g.nodes:
        g.nodes[n]["community"] = order[g.nodes[n]["community"]]


def layout(g: nx.DiGraph) -> dict:
    u = nx.Graph()
    u.add_nodes_from(g.nodes)
    for a, b, d in g.edges(data=True):
        w = d["weight"] + (u[a][b]["weight"] if u.has_edge(a, b) else 0)
        u.add_edge(a, b, weight=w)
    # Логарифм веса, чтобы толстые связи внутри холдингов не стягивали всё в точку.
    for _, _, d in u.edges(data=True):
        d["w"] = 1 + math.log1p(d["weight"])
    connected = [n for n in u if u.degree(n) > 0]
    isolates = [n for n in u if u.degree(n) == 0]
    pos = nx.forceatlas2_layout(
        u.subgraph(connected), max_iter=600, scaling_ratio=4.0, gravity=1.0,
        strong_gravity=False, weight="w", linlog=True, seed=42,
    )
    # Каналы без связей — аккуратным кольцом вокруг графа, а не на краю света.
    if connected:
        cx = sum(pos[n][0] for n in connected) / len(connected)
        cy = sum(pos[n][1] for n in connected) / len(connected)
        dists = sorted(math.dist(pos[n], (cx, cy)) for n in connected)
        radius = dists[int(len(dists) * 0.95) - 1 if len(dists) > 1 else 0] * 1.15 or 1.0
    else:
        cx = cy = 0.0
        radius = 1.0
    for i, n in enumerate(isolates):
        a = 2 * math.pi * i / max(1, len(isolates))
        pos[n] = (cx + radius * math.cos(a), cy + radius * math.sin(a))
    return pos


def main() -> None:
    load_dotenv(ROOT / ".env")
    with psycopg.connect(os.environ["DATABASE_URL"]) as conn:
        g = load_graph(conn, include_all=False)
        add_metrics(g)
        renumber_communities(g)
        pos = layout(g)

        with conn.cursor() as cur:
            cur.execute("delete from metrics")
            cur.executemany(
                """insert into metrics (channel_id, pagerank, community, in_strength, out_strength, x, y)
                   values (%s, %s, %s, %s, %s, %s, %s)""",
                [
                    (n, d["pagerank"], d["community"], d["in_strength"], d["out_strength"],
                     float(pos[n][0]), float(pos[n][1]))
                    for n, d in g.nodes(data=True)
                ],
            )
        conn.commit()
    n_comm = len({d["community"] for _, d in g.nodes(data=True)})
    print(f"Метрики сохранены: {g.number_of_nodes()} каналов, {n_comm} сообществ")


if __name__ == "__main__":
    main()

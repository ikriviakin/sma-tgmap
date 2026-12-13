"""Выгружает граф каналов из Postgres в GEXF (для Gephi) и печатает первые метрики.

    python export_gexf.py                  # только обойдённые каналы
    python export_gexf.py --all            # плюс встреченные, но не обойдённые
    python export_gexf.py -o ../out/g.gexf

Направление рёбер: источник -> кто берёт (поток информации).
"""

import argparse
import os
from collections import defaultdict
from pathlib import Path

import networkx as nx
import psycopg
from dotenv import load_dotenv

ROOT = Path(__file__).resolve().parent.parent


def load_graph(conn, include_all: bool) -> nx.DiGraph:
    g = nx.DiGraph()
    nodes_sql = """
        select id, coalesce(username, ''), coalesce(title, ''), coalesce(participants, 0),
               crawled_at is not null, coalesce(depth, -1)
        from channels
    """
    if not include_all:
        nodes_sql += " where crawled_at is not null"
    for cid, username, title, participants, crawled, depth in conn.execute(nodes_sql):
        g.add_node(
            cid,
            label=title or username or str(cid),
            username=username,
            participants=participants,
            crawled=crawled,
            depth=depth,
        )

    weights = defaultdict(lambda: defaultdict(int))
    for src, dst, kind, weight in conn.execute("select src, dst, kind, weight from edges"):
        if src in g and dst in g:
            weights[(src, dst)][kind] += weight
    for (src, dst), by_kind in weights.items():
        g.add_edge(
            src,
            dst,
            weight=sum(by_kind.values()),
            forward=by_kind.get("forward", 0),
            mention=by_kind.get("mention", 0),
            link=by_kind.get("link", 0),
            copy=by_kind.get("copy", 0),  # копипаста без указания источника
        )
    return g


def add_metrics(g: nx.DiGraph) -> None:
    # PageRank считаем по "цитированию": кто берёт -> у кого берёт,
    # поэтому важными оказываются источники.
    pr = nx.pagerank(g.reverse(copy=False), weight="weight") if g.number_of_edges() else {}
    communities = (
        nx.community.louvain_communities(g.to_undirected(), weight="weight", seed=42)
        if g.number_of_edges()
        else []
    )
    community_of = {n: i for i, comm in enumerate(communities) for n in comm}
    for n in g.nodes:
        g.nodes[n]["pagerank"] = pr.get(n, 0.0)
        g.nodes[n]["community"] = community_of.get(n, -1)
        g.nodes[n]["in_strength"] = g.in_degree(n, weight="weight")   # сколько берёт
        g.nodes[n]["out_strength"] = g.out_degree(n, weight="weight")  # сколько берут у него


def main() -> None:
    load_dotenv(ROOT / ".env")
    ap = argparse.ArgumentParser()
    ap.add_argument("--all", action="store_true", help="включить необойдённые каналы")
    ap.add_argument("-o", "--out", default=str(ROOT / "out" / "graph.gexf"))
    args = ap.parse_args()

    with psycopg.connect(os.environ["DATABASE_URL"]) as conn:
        g = load_graph(conn, args.all)
    add_metrics(g)

    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    nx.write_gexf(g, out)

    n_comm = len({d["community"] for _, d in g.nodes(data=True)})
    print(f"Узлов: {g.number_of_nodes()}, рёбер: {g.number_of_edges()}, сообществ: {n_comm}")
    print(f"Сохранено: {out}\n")
    print("Топ-15 по PageRank (главные источники):")
    top = sorted(g.nodes(data=True), key=lambda x: x[1]["pagerank"], reverse=True)[:15]
    for _, d in top:
        print(f"  {d['pagerank']:.4f}  [{d['community']:>2}]  {d['label']}  @{d['username']}")


if __name__ == "__main__":
    main()

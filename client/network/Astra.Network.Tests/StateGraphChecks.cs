using System.Security.Cryptography;
using System.Text;
using Astra.Network;
using Astra.Network.Wire;
using Google.Protobuf;

internal static class StateGraphChecks
{
    private const string Collection = "fixture.graph";
    private const string Declaration = """
        {"version":1,"collection":"fixture.graph","root":"room","types":{
            "room":[{"name":"gates","type":"map","target":"gate"},{"name":"focus","type":"ref","target":"gate"}],
            "gate":[{"name":"label","type":"string"},{"name":"locks","type":"list","target":"lock"},
                    {"name":"primary","type":"ref","target":"lock"}],
            "lock":[{"name":"progress","type":"int64"},{"name":"gate","type":"ref","target":"gate"}]
        }}
        """;

    internal static void Run()
    {
        var schema = StateGraph.Parse(Declaration);
        var contracts = new StateContracts();
        contracts.Collections.Add(new CollectionContract
        {
            Collection = Collection,
            GraphFingerprint = ByteString.CopyFrom(SHA256.HashData(Encoding.UTF8.GetBytes(Declaration))),
        });
        schema.CheckContract(contracts);
        Reject(() => StateGraph.Parse("\n" + Declaration).CheckContract(contracts));
        Reject(() => StateGraph.Parse(Declaration.Replace("target\":\"lock", "target\":\"missing")));
        Reject(() => StateGraph.Parse(Declaration.Replace("name\":\"primary", "name\":\"locks")));

        var records = new RoomRecordReplica();
        var graph = new StateGraphReplica(schema);
        records.Resetting += graph.Reset;
        var updates = 0;
        records.Committed += (_, upserts, removed) =>
        {
            Require(records.Ready, "The graph saw an uncommitted record view.");
            if (graph.Apply(upserts, removed))
                updates++;
        };

        records.BeginBaseline(new Welcome
        {
            Baseline = new Snapshot { Tick = 10 },
            StateContracts = contracts,
            RecordBaselinePending = true,
        });
        records.Apply(Patch(10, true, 0, [Value("demo.demo.gates.north", "\"gate\""), Value("demo.gate.primary", "\"lock\"")]));
        Require(graph.Roots.Count == 0 && updates == 0, "A partial baseline exposed graph nodes.");
        records.Apply(Patch(10, false, 1,
        [
            Value("demo.demo", "\"room\""), Value("demo.demo.focus", "\"gate\""), Value("demo.gate", "\"gate\""),
            Value("demo.gate.label", "\"original\""), Value("demo.gate.locks.0", "\"lock\""), Value("demo.lock", "\"lock\""),
            Value("demo.lock.progress", "1"), Value("demo.lock.gate", "\"gate\""),
        ]));
        var root = graph.Roots["demo"];
        var gate = root.Map("gates")["north"];
        var @lock = gate.List("locks")[0];
        Require(updates == 1 && @lock.Get<long>("progress") == 1 && gate.Get<string>("label") == "original" &&
            ReferenceEquals(root.Reference("focus"), gate) && ReferenceEquals(gate.Reference("primary"), @lock) &&
            ReferenceEquals(@lock.Reference("gate"), gate), "Shared or cyclic references resolved to different instances.");

        records.Apply(Patch(11, false, 0, [Value("demo.lock.progress", "2")]));
        Require(updates == 2 && ReferenceEquals(graph.Roots["demo"], root) &&
            ReferenceEquals(gate.List("locks")[0], @lock) && @lock.Get<long>("progress") == 2,
            "A scalar patch recreated nodes or changed an unrelated relationship.");

        records.Apply(Patch(12, true, 0, [Value("demo.gate.locks.0", "\"backup\"")]));
        Require(ReferenceEquals(gate.List("locks")[0], @lock) && updates == 2, "A partial patch published a list change.");
        records.Apply(Patch(12, false, 1, [Value("demo.backup", "\"lock\""), Value("demo.gate.locks.1", "\"lock\"")]));
        var backup = gate.List("locks")[0];
        Require(updates == 3 && backup.Id == "backup" && !backup.TryGet<long>("progress", out _) &&
            ReferenceEquals(gate.List("locks")[1], @lock), "Graph list insertion or optional scalar decoding failed.");

        Reject(() => graph.Apply(Data(Value("demo.lock.progress", "3"), Value("else.else", "\"room\""),
            Value("else.else.focus", "\"absent\"")), []));
        Reject(() => graph.Apply(Data(Value("demo.demo.focus", "\"backup\"")), []));
        Reject(() => graph.Apply(Data(Value("demo.gate.locks.01", "\"backup\"")), []));
        Reject(() => graph.Apply(Data(), [new(Collection, "demo.backup")]));
        Require(@lock.Get<long>("progress") == 2 && ReferenceEquals(gate.List("locks")[0], backup) && graph.Roots.Count == 1,
            "A rejected graph update mutated the published view.");

        records.Apply(Patch(13, false, 0, [Value("demo.gate.locks.0", "\"lock\"")],
            ["demo.gate.locks.1", "demo.backup", "demo.gate.label"]));
        Require(updates == 4 && !backup.IsPresent && gate.Get<string>("label") is null &&
            ReferenceEquals(gate.List("locks").Single(), @lock), "Removed nodes or fields remained in the view.");

        var welcome = new Welcome { Baseline = new Snapshot { Tick = 1 }, StateContracts = contracts };
        welcome.Records.Add(Value("demo.demo", "\"room\""));
        records.BeginBaseline(welcome);
        Require(updates == 5 && !root.IsPresent && !gate.IsPresent && !@lock.IsPresent &&
            graph.Roots["demo"] != root && graph.Roots["demo"].Map("gates").Count == 0 &&
            graph.Roots["demo"].Reference("focus") is null, "A reconnect kept nodes from the previous graph baseline.");
    }

    private static RecordPatch Patch(ulong tick, bool more, uint part, StateRecord[] upserts, string[]? removed = null)
    {
        var patch = new RecordPatch { Tick = tick, PartIndex = part, MoreParts = more };
        patch.Upserts.AddRange(upserts);
        if (removed is not null)
            patch.Removed.AddRange(removed.Select(id => new RecordKey { Collection = Collection, Id = id }));
        return patch;
    }

    private static StateRecord Value(string id, string json) => new()
    {
        Key = new RecordKey { Collection = Collection, Id = id }, Data = ByteString.CopyFromUtf8(json),
    };

    private static Dictionary<RoomRecordKey, ReadOnlyMemory<byte>> Data(params StateRecord[] entries) =>
        entries.ToDictionary(entry => new RoomRecordKey(entry.Key.Collection, entry.Key.Id), entry => entry.Data.Memory);

    private static void Require(bool valid, string message)
    {
        if (!valid)
            throw new InvalidOperationException(message);
    }

    private static void Reject(System.Action read)
    {
        try
        {
            read();
        }
        catch (InvalidDataException)
        {
            return;
        }
        throw new InvalidOperationException("Malformed state graph was accepted.");
    }
}

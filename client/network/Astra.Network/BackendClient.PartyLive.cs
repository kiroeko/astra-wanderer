using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public enum BackendPartyEventKind { Snapshot, Roster, Leader, Ended, Data, DataGap }

public sealed record BackendPartyData(string PartyId, ulong Sequence, string SenderAccountId, long OpCode, byte[] Data);

public sealed record BackendPartyEvent(BackendPartyEventKind Kind, string? PartyId = null, BackendParty? Party = null,
    string? LeaderId = null, string? Reason = null, BackendPartyData? Data = null, ulong? AfterSequence = null);

public sealed partial class BackendClient
{
    public Task SendPartyDataAsync(string party, long opCode, byte[] data, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, $"v1/parties/{Uri.EscapeDataString(party)}/data", new { OpCode = opCode, Data = data }, stop);

    /// <summary>Subscribe to the current session's party. A new stream starts with a snapshot and live data.</summary>
    public async IAsyncEnumerable<BackendPartyEvent> PartyLiveAsync([EnumeratorCancellation] CancellationToken stop = default)
    {
        using var response = await OpenEventStreamAsync("v1/parties/live", stop);
        using var reader = new StreamReader(await response.Content.ReadAsStreamAsync(stop));
        string? kind = null;
        string? data = null;
        while (await reader.ReadLineAsync(stop) is { } line)
        {
            if (line.StartsWith("event: ", StringComparison.Ordinal))
                kind = line[7..];
            else if (line.StartsWith("data: ", StringComparison.Ordinal))
                data = line[6..];
            else if (line.Length == 0)
            {
                if (data is not null && ReadPartyLiveEvent(kind, data) is { } update)
                    yield return update;
                kind = null;
                data = null;
            }
        }
    }

    private static BackendPartyEvent? ReadPartyLiveEvent(string? kind, string payload)
    {
        T Read<T>() where T : class => JsonSerializer.Deserialize<T>(payload, JsonOptions)
            ?? throw new InvalidDataException("The party event is missing its payload.");

        switch (kind)
        {
            case "party_snapshot":
            case "party_roster":
                var party = Read<PartyResponse>().Party;
                return new(kind == "party_snapshot" ? BackendPartyEventKind.Snapshot : BackendPartyEventKind.Roster, party?.Id, party);
            case "party_leader":
                var leader = Read<PartyLeader>();
                return new(BackendPartyEventKind.Leader, leader.PartyId, LeaderId: leader.LeaderId);
            case "party_ended":
                var end = Read<PartyEnded>();
                return new(BackendPartyEventKind.Ended, end.PartyId, Reason: end.Reason);
            case "party_data_gap":
                var gap = Read<PartyDataGap>();
                return new(BackendPartyEventKind.DataGap, gap.PartyId, AfterSequence: gap.AfterSequence);
            case "party_data":
                var data = Read<BackendPartyData>();
                return new(BackendPartyEventKind.Data, data.PartyId, Data: data);
            default:
                return null;
        }
    }

    private sealed record PartyLeader(string PartyId, string LeaderId);
    private sealed record PartyEnded(string PartyId, string Reason);
    private sealed record PartyDataGap(string PartyId, ulong AfterSequence);
}

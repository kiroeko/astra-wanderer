using System.Text.Json;

namespace Astra.Network;

public enum StateGraphValueKind { Boolean = 1, Integer, Decimal, String }

/// <summary>A typed scalar in a StateGraph values collection.</summary>
public readonly record struct StateGraphValue
{
    private readonly long _number;
    private readonly string? _text;

    public StateGraphValueKind Kind { get; }

    private StateGraphValue(StateGraphValueKind kind, long number = 0, string? text = null) =>
        (Kind, _number, _text) = (kind, number, text);

    public bool AsBoolean() => Kind == StateGraphValueKind.Boolean ? _number != 0 : throw WrongType();
    public long AsInteger() => Kind == StateGraphValueKind.Integer ? _number : throw WrongType();
    /// <summary>The exact signed count of thousandths from the authority.</summary>
    public int AsDecimalRaw() => Kind == StateGraphValueKind.Decimal ? (int)_number : throw WrongType();
    public decimal AsDecimal() => AsDecimalRaw() / 1000m;
    public string AsString() => Kind == StateGraphValueKind.String ? _text! : throw WrongType();

    private InvalidOperationException WrongType() => new($"State graph value has kind {Kind}.");

    internal static StateGraphValue Read(ReadOnlySpan<byte> encoded)
    {
        try
        {
            var reader = new Utf8JsonReader(encoded);
            if (!reader.Read() || reader.TokenType != JsonTokenType.StartArray || !reader.Read() ||
                reader.TokenType != JsonTokenType.String)
                throw new InvalidDataException("A state graph value needs a type and payload.");
            var type = reader.GetString();
            if (!reader.Read())
                throw new InvalidDataException("A state graph value is missing its payload.");
            var value = type switch
            {
                "bool" when reader.TokenType is JsonTokenType.True or JsonTokenType.False =>
                    new StateGraphValue(StateGraphValueKind.Boolean, reader.GetBoolean() ? 1 : 0),
                "int64" when reader.TokenType == JsonTokenType.Number && reader.TryGetInt64(out var integer) =>
                    new StateGraphValue(StateGraphValueKind.Integer, integer),
                "decimal" when reader.TokenType == JsonTokenType.Number && reader.TryGetInt32(out var raw) =>
                    new StateGraphValue(StateGraphValueKind.Decimal, raw),
                "string" when reader.TokenType == JsonTokenType.String =>
                    new StateGraphValue(StateGraphValueKind.String, text: reader.GetString()),
                _ => throw new InvalidDataException("The state graph value does not match its declared type."),
            };
            if (!reader.Read() || reader.TokenType != JsonTokenType.EndArray || reader.Read())
                throw new InvalidDataException("Unexpected data after the state graph value.");
            return value;
        }
        catch (JsonException error)
        {
            throw new InvalidDataException("Malformed state graph value.", error);
        }
    }
}

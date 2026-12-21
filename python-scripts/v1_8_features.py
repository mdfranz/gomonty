# Runtime features added in Monty v1.7.0 and v1.8.0-beta.4.
import asyncio
import io
import statistics
import textwrap
from math import *

from pydantic import TypeAdapter


def generator():
    yield 1
    yield from [2, 3]


assert list(generator()) == [1, 2, 3]


class Base:
    def value(self):
        return 1


class Child(Base):
    def value(self):
        return super().value() + 1


assert Child().value() == 2

deleted = 1
del deleted
try:
    deleted
except NameError:
    deleted = "gone"
assert deleted == "gone"
mapping = {1: 2}
del mapping[1]
assert mapping == {}


async def echo(number):
    return number


async def run_tasks():
    first = asyncio.create_task(echo(1))
    second = asyncio.create_task(echo(2))
    done, pending = await asyncio.wait([first, second])
    assert len(done) == 2 and not pending
    return await first + await second


assert asyncio.run(run_tasks()) == 3

buffer = io.StringIO()
buffer.write("text")
assert buffer.getvalue() == "text"
assert io.BytesIO(b"ab").read() == b"ab"

assert statistics.mean([1, 2, 3]) == 2
assert statistics.median([1, 3, 2]) == 2
assert TypeAdapter(list[int]).validate_python(["1", 2]) == [1, 2]

# `from math import *`, plus textwrap from the vendored CPython stdlib.
assert floor(1.5) == 1
assert textwrap.dedent("  a\n  b") == "a\nb"
print("v1.8 features ok")

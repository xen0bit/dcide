import math


def circle_area(radius):
    """The area of a circle, for a radius of 0 or more."""
    if radius < 0:
        raise ValueError("radius is negative")
    return math.pi * radius**2


def square_area(side):
    return side * side
